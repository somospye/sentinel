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
func TestCaseReadsDoNotAuthorizeWrites(t *testing.T) {
	m := coverageManager(t)
	msg := coverageMessage("")
	m.review(nil, msg, ScamImageReason, false)
	if err := os.WriteFile(filepath.Join(m.cases.dir, "2.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.GetCase("2", "1"); err != nil {
		t.Fatal(err)
	}
	s := &actionSession{}
	if m.ConfirmCase(s, "2", "1", "8") == nil || s.kicks != 0 {
		t.Fatal("kick while locked")
	}
	if err := os.Remove(filepath.Join(m.cases.dir, "2.lock")); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCaseStore(m.cases.dir).invalidateConfirmation(msg); err != nil {
		t.Fatal(err)
	}
	c, err := m.GetCase("2", "1")
	if err != nil || !c.ReviewOnly || m.ConfirmCase(s, "2", "1", "8") == nil || s.kicks != 0 {
		t.Fatal("stale permission after external write")
	}
	if err := os.WriteFile(filepath.Join(m.cases.dir, "2.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.GetCase("2", "1"); err == nil {
		t.Fatal("read invalid data")
	}
	if err := m.RecordFeedback("2", "1", "8", "fp"); err != nil {
		t.Fatal(err)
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
	var others sync.WaitGroup
	for range 20 {
		others.Go(func() {
			if err := m.ConfirmCase(s, c.GuildID, c.ID, "5"); err == nil {
				t.Error("another moderator confirmed the in-flight case")
			}
		})
	}
	others.Wait()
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

func TestEditAfterFailedDeleteKeepsPreviousSanctions(t *testing.T) {
	for _, failure := range []error{os.ErrPermission, &net.OpError{Op: "read", Err: errors.New("reset")}} {
		m := coverageManager(t)
		s := &actionSession{deleteErr: failure}
		msg := coverageMessage("")
		msg.Attachments = nil
		msg.Mentions = make([]*discordgo.User, 6)
		m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
		first, err := m.GetCase("2", "1")
		if err != nil || first.Timeout != Applied || first.TimeoutUntil == nil || first.Deletion != operationStatus(failure) {
			t.Fatalf("original: %+v %v", first, err)
		}
		m.GuildConfig["2"].SemanticDetection = true // model unavailable
		msg.Mentions, msg.Content = nil, "mensaje editado"
		m.AnalyzeMessageEdit(s, &discordgo.MessageUpdate{Message: msg})
		pending, err := m.ListCases("2", "", true)
		if err != nil || len(pending) != 1 || pending[0].Reason != semanticFailure || !pending[0].ReviewOnly {
			t.Fatalf("lost manual review: %+v %v", pending, err)
		}
		if m.ConfirmCase(s, "2", "1", "9") == nil {
			t.Fatal("allowed a kick")
		}
		if err := m.DiscardCase("2", "1", "9"); err != nil {
			t.Fatal(err)
		}
		m.GuildConfig["2"].SemanticDetection = false
		msg.Mentions, msg.Content = make([]*discordgo.User, 7), "otra edición"
		m.AnalyzeMessageEdit(s, &discordgo.MessageUpdate{Message: msg})
		c, err := NewCaseStore(m.cases.dir).Get("2", "1")
		if err != nil || c.Status != "pending" || !c.ReviewOnly || c.Deletion != first.Deletion || c.TimeoutUntil == nil || !first.TimeoutUntil.Equal(*c.TimeoutUntil) || c.Result != first.Result {
			t.Fatalf("lost previous outcome: %+v %v", c, err)
		}
		if s.kicks != 0 || s.timeouts != 1 || s.deletes != 1 {
			t.Fatalf("repeated sanctions: %+v", s)
		}
	}
}

func TestCaseStoreFailureAlertsWithoutSanction(t *testing.T) {
	for _, mode := range []string{"action", "review", "action with image"} {
		t.Run(mode, func(t *testing.T) {
			m := coverageManager(t)
			m.configPath = filepath.Join(t.TempDir(), "config.json")
			m.GuildConfig["2"].LogChannelID = "staff"
			lock := filepath.Join(m.cases.dir, "2.lock")
			if err := os.WriteFile(lock, nil, 0600); err != nil {
				t.Fatal(err)
			}
			msg := coverageMessage("")
			msg.Content = "comparte tu contraseña"
			if mode != "review" {
				msg.Mentions = make([]*discordgo.User, 6)
			}
			if mode != "action with image" {
				msg.Attachments = nil
			}
			s := &actionSession{}
			m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
			m.imageJobs.stop()
			if s.deletes+s.kicks+s.timeouts != 0 || s.sends < 1 || s.noticeChannel != "staff" {
				t.Fatalf("lost alert or sanctioned: %+v", s)
			}
			if mode != "action with image" {
				return
			}
			m.recoverReviews() // store still locked: keep the journal
			if err := os.Remove(lock); err != nil {
				t.Fatal(err)
			}
			m.recoverReviews()
			c, err := m.GetCase("2", "1")
			if err != nil || !c.ReviewOnly || c.Status != "pending" {
				t.Fatalf("recovery: %+v %v", c, err)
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
