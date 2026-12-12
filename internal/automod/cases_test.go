package automod

import (
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestReopenLegacyCaseWithoutPurge(t *testing.T) {
	dir := t.TempDir()
	const legacy = `{"1":{"id":"1","guild_id":"2","user_id":"3","status":"closed","result":"Purga incompleta"}}`
	if err := os.WriteFile(filepath.Join(dir, "2.json"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := NewCaseStore(dir).Get("2", "1")
	if err != nil || c.Result != "Purga incompleta" || c.Purge != nil || c.MessageActions != (MessageActions{}) {
		t.Fatalf("legacy case: %+v, error: %v", c, err)
	}
}

func TestCaseIsolationAndPersistence(t *testing.T) {
	dir := t.TempDir()
	s := NewCaseStore(dir)
	c := Case{ID: "123", GuildID: "456", UserID: "789", Reason: "scam", Status: "pending"}
	if err := s.create(c); err != nil {
		t.Fatal(err)
	}
	c2, err := NewCaseStore(dir).Get("456", "123")
	if err != nil || c2.UserID != "789" {
		t.Fatalf("reopen: %+v %v", c2, err)
	}
	if _, err = s.Get("457", "123"); err == nil {
		t.Fatal("cross-guild lookup succeeded")
	}
	list, err := s.List("456", "789", true)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %+v %v", list, err)
	}
}
func TestCaseClaimOnlyOnce(t *testing.T) {
	s := NewCaseStore(t.TempDir())
	if err := s.create(Case{ID: "1", GuildID: "2", UserID: "3", Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	success := 0
	for n := 0; n < 20; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.transition("2", "1", "pending", "executing", "4", ActionResult{Summary: "claimed"}) == nil {
				mu.Lock()
				success++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if success != 1 {
		t.Fatalf("claims: %d", success)
	}
	if err := NewCaseStore(s.dir).transition("2", "1", "pending", "executing", "4", ActionResult{}); err == nil {
		t.Fatal("claim repeated after restart")
	}
}

type caseSession struct {
	BotSession
	kick func(guild, user string) error
}

func (s caseSession) GuildMemberDelete(guild, user string, _ ...discordgo.RequestOption) error {
	return s.kick(guild, user)
}

func TestConfirmCaseKicksOnlyOnce(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{cases: NewCaseStore(dir)}
	c := Case{ID: "1", GuildID: "2", UserID: "3", Status: "pending"}
	if err := m.cases.create(c); err != nil {
		t.Fatal(err)
	}

	var kicks atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	s := caseSession{kick: func(guild, user string) error {
		if guild != c.GuildID || user != c.UserID {
			t.Errorf("unexpected kick target: guild=%s user=%s", guild, user)
		}
		if kicks.Add(1) == 1 {
			close(entered)
			<-release
		}
		return nil
	}}

	first := make(chan error, 1)
	go func() { first <- m.ConfirmCase(s, c.GuildID, c.ID, "4") }()
	select {
	case <-entered: // Discord has not answered the first moderator yet.
	case err := <-first:
		t.Fatalf("first confirmation returned without requesting a kick: %v", err)
	}
	if err := m.ConfirmCase(s, c.GuildID, c.ID, "5"); err == nil {
		t.Error("second moderator confirmed the in-flight case")
	}
	unblock()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if n := kicks.Load(); n != 1 {
		t.Fatalf("concurrent confirmations requested %d kicks; want 1", n)
	}

	reopened := &Manager{cases: NewCaseStore(dir)}
	if err := reopened.ConfirmCase(s, c.GuildID, c.ID, "5"); err == nil {
		t.Error("confirmed again after reopening the store")
	}
	if n := kicks.Load(); n != 1 {
		t.Errorf("kick count after reopening: %d; want 1", n)
	}
	got, err := reopened.GetCase(c.GuildID, c.ID)
	if err != nil || got.Status != "confirmed" || got.Kick != Applied || got.Reviewer != "4" {
		t.Fatalf("persisted status=%q kick=%q reviewer=%q err=%v; want confirmed and applied by 4", got.Status, got.Kick, got.Reviewer, err)
	}
}

func TestConfirmCasePersistsKickFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want OperationStatus
	}{
		{"discord_403", &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusForbidden}}, Rejected},
		{"connection_lost", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset")}, Unconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			m := &Manager{cases: NewCaseStore(dir)}
			c := Case{ID: "1", GuildID: "2", UserID: "3", Status: "pending"}
			if err := m.cases.create(c); err != nil {
				t.Fatal(err)
			}
			s := &actionSession{kickErr: tc.err}
			if err := m.ConfirmCase(s, c.GuildID, c.ID, "4"); !errors.Is(err, tc.err) {
				t.Fatalf("expected kick error, got %v", err)
			}
			reopened := &Manager{cases: NewCaseStore(dir)}
			if err := reopened.ConfirmCase(s, c.GuildID, c.ID, "5"); err == nil {
				t.Fatal("second confirmation accepted")
			}
			got, err := reopened.GetCase(c.GuildID, c.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Kick != tc.want || got.Reviewer != "4" || s.kicks != 1 {
				t.Fatalf("kick=%q reviewer=%q calls=%d; want %q, original reviewer, one call", got.Kick, got.Reviewer, s.kicks, tc.want)
			}
		})
	}
}

func TestInvalidGuildID(t *testing.T) {
	s := NewCaseStore(t.TempDir())
	if _, err := s.List("../escape", "", false); err == nil {
		t.Fatal("accepted invalid guild")
	}
}
