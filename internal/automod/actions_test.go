package automod

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

type actionSession struct {
	BotSession
	deleteErr, kickErr, timeoutErr, sendErr, channelsErr, messagesErr error
	deletes, kicks, timeouts, sends, channelLists                     int
	deletedID, timeoutUserID                                          string
	timeoutUntil                                                      time.Time
	noticeChannel                                                     string
	notice                                                            *discordgo.MessageSend
}

func (s *actionSession) ChannelMessageDelete(_, id string, _ ...discordgo.RequestOption) error {
	s.deletedID = id
	s.deletes++
	return s.deleteErr
}
func (s *actionSession) GuildMemberDelete(_, _ string, _ ...discordgo.RequestOption) error {
	s.kicks++
	return s.kickErr
}
func (s *actionSession) GuildMemberTimeout(_, user string, until *time.Time, _ ...discordgo.RequestOption) error {
	s.timeoutUserID = user
	s.timeouts++
	s.timeoutUntil = *until
	return s.timeoutErr
}
func (s *actionSession) GuildChannels(_ string, _ ...discordgo.RequestOption) ([]*discordgo.Channel, error) {
	s.channelLists++
	return []*discordgo.Channel{{ID: "c", Type: discordgo.ChannelTypeGuildText}}, s.channelsErr
}
func (s *actionSession) ChannelMessages(_ string, _ int, _, _, _ string, _ ...discordgo.RequestOption) ([]*discordgo.Message, error) {
	return nil, s.messagesErr
}
func (s *actionSession) ChannelMessageSendComplex(channel string, data *discordgo.MessageSend, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	s.noticeChannel = channel
	s.sends++
	s.notice = data
	return nil, s.sendErr
}

func TestTakeActionReportsRejectedTimeout(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{cases: NewCaseStore(dir), GuildConfig: map[string]*Config{"2": {LogChannelID: "mod-log"}}}
	msg := &discordgo.Message{ID: "1", ChannelID: "3", GuildID: "2", Author: &discordgo.User{ID: "4"}}
	s := &actionSession{timeoutErr: errors.New("rejected")}

	result := m.TakeAction(s, msg, "Spam", time.Minute)

	if s.deletedID != msg.ID || s.timeoutUserID != msg.Author.ID {
		t.Fatalf("mensaje borrado: %q; usuario para aislamiento: %q", s.deletedID, s.timeoutUserID)
	}
	if s.noticeChannel != "mod-log" || s.notice == nil || len(s.notice.Embeds) != 1 {
		t.Fatal("se esperaba un aviso en el canal de moderación")
	}
	c, err := NewCaseStore(dir).Get(msg.GuildID, msg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Deletion != Applied || c.Timeout != Rejected || c.TimeoutUntil != nil || c.MessageActions != result.MessageActions || c.Result != result.Summary {
		t.Fatalf("reopened case: deletion=%q timeout=%q until=%v", c.Deletion, c.Timeout, c.TimeoutUntil)
	}
	const want = "Mensaje eliminado · Aislamiento no aplicado"
	if got := s.notice.Embeds[0].Description; !strings.Contains(got, want) {
		t.Errorf("aviso: %q; debe incluir %q", got, want)
	}
}

func TestActionPartialAndNotificationFailure(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{cases: NewCaseStore(dir), GuildConfig: map[string]*Config{"2": {LogChannelID: "log"}}}
	msg := &discordgo.Message{ID: "1", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "4"}}
	msg.Content = "sensitive message"
	s := &actionSession{deleteErr: errors.New("delete"), sendErr: errors.New("send")}
	got := m.TakeAction(s, msg, "Spam", time.Minute)
	if got.Deletion != Rejected || got.Timeout != Applied || got.TimeoutUntil == nil || !strings.Contains(got.Summary, fmt.Sprintf("Mensaje no eliminado · Aislamiento aplicado hasta <t:%d:f>", got.TimeoutUntil.Unix())) {
		t.Fatal(got)
	}
	c, err := NewCaseStore(dir).Get(msg.GuildID, msg.ID)
	if err != nil || c.Deletion != Rejected || c.Timeout != Applied || c.TimeoutUntil == nil || !c.TimeoutUntil.Equal(s.timeoutUntil) {
		t.Fatalf("reopened case: %+v, error: %v, want expiration %v", c, err, s.timeoutUntil)
	}
	if s.deletes != 1 || s.timeouts != 1 || s.sends != 1 {
		t.Fatalf("retries: %+v", s)
	}
	if strings.Contains(s.notice.Embeds[0].Description, "sensitive") || len(s.notice.Files) != 0 {
		t.Fatal("notice contains sensitive evidence")
	}
}

func TestTakeActionDoesNotRepeatAppliedSanctionsAfterNoticeFailure(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{cases: NewCaseStore(dir), GuildConfig: map[string]*Config{"2": {LogChannelID: "staff"}}}
	msg := &discordgo.Message{ID: "1", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "4"}}
	s := &actionSession{sendErr: errors.New("staff notice rejected")}
	m.TakeAction(s, msg, "Spam", time.Minute)
	if s.sends != 1 || s.noticeChannel != "staff" || s.deletes != 1 || s.timeouts != 1 {
		t.Fatalf("first delivery: deletes=%d timeouts=%d notices=%d channel=%q", s.deletes, s.timeouts, s.sends, s.noticeChannel)
	}

	reopened := &Manager{cases: NewCaseStore(dir), GuildConfig: m.GuildConfig}
	c, err := reopened.GetCase(msg.GuildID, msg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Deletion != Applied || c.Timeout != Applied || c.TimeoutUntil == nil || !c.TimeoutUntil.Equal(s.timeoutUntil) || s.timeoutUntil.IsZero() {
		t.Fatalf("reopened case: %+v; want both actions applied until %v", c.MessageActions, s.timeoutUntil)
	}
	reopened.TakeAction(s, msg, "Spam", time.Minute)
	if s.deletes != 1 || s.timeouts != 1 || s.sends != 1 {
		t.Fatalf("after redelivery: deletes=%d timeouts=%d; want one each", s.deletes, s.timeouts)
	}
}

func TestKickAndPurgePersistsKickFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want OperationStatus
		text string
	}{
		{"discord_403", &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusForbidden}}, Rejected, "Expulsión no aplicada"},
		{"network_failure", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset")}, Unconfirmed, "Expulsión no confirmada"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			m := &Manager{cases: NewCaseStore(dir)}
			msg := &discordgo.Message{ID: "1", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "4"}}
			s := &actionSession{kickErr: tc.err}
			result := m.KickAndPurge(s, msg, "Scam")
			m = &Manager{cases: NewCaseStore(dir)}
			c, err := m.GetCase(msg.GuildID, msg.ID)
			if err != nil {
				t.Fatal(err)
			}
			if c.Kick != tc.want || result.Kick != tc.want || c.Purge != nil || result.Purge != nil {
				t.Fatalf("kick: returned %q, reopened %q; want %q and no purge", result.Kick, c.Kick, tc.want)
			}
			if c.Result != "Mensaje eliminado · "+tc.text+" · Purga no intentada" || result.Summary != c.Result {
				t.Fatalf("unexpected summary: returned %q, reopened %q", result.Summary, c.Result)
			}
			// Redelivery after restart must not retry an uncertain or rejected kick.
			m.KickAndPurge(s, msg, "Scam")
			if s.kicks != 1 || s.channelLists != 0 || s.deletes != 1 {
				t.Fatalf("kicks=%d, purge scans=%d, message deletes=%d", s.kicks, s.channelLists, s.deletes)
			}
		})
	}
}

func TestKickFailureAndIncompletePurge(t *testing.T) {
	m := coverageManager(t)
	m.GuildConfig["2"].LogChannelID = "log"
	msg := coverageMessage("")
	s := &actionSession{kickErr: errors.New("kick")}
	got := m.KickAndPurge(s, msg, "Scam")
	if !strings.Contains(got.Summary, "Expulsión no aplicada") || !strings.Contains(got.Summary, "Purga no intentada") || s.sends != 1 {
		t.Fatal(got)
	}
	msg.ID = "6"
	s = &actionSession{messagesErr: errors.New("fetch")}
	got = m.KickAndPurge(s, msg, "Scam")
	if !strings.Contains(got.Summary, "Expulsión aplicada") || !strings.Contains(got.Summary, "Purga incompleta") {
		t.Fatal(got)
	}
}

type partialPurgeSession struct {
	actionSession
	batches    [][]string
	individual []string
	reads      []string
}

func (*partialPurgeSession) GuildChannels(string, ...discordgo.RequestOption) ([]*discordgo.Channel, error) {
	return []*discordgo.Channel{{ID: "hidden", Type: discordgo.ChannelTypeGuildText}, {ID: "c", Type: discordgo.ChannelTypeGuildText}, {ID: "voice", Type: discordgo.ChannelTypeGuildVoice}}, nil
}

func (s *partialPurgeSession) ChannelMessages(channel string, limit int, before, after, around string, _ ...discordgo.RequestOption) ([]*discordgo.Message, error) {
	s.reads = append(s.reads, fmt.Sprintf("%s:%d:%s:%s:%s", channel, limit, before, after, around))
	if channel == "hidden" {
		return nil, errors.New("missing access")
	}
	author := &discordgo.User{ID: "4"}
	return []*discordgo.Message{{ID: "11", Author: author}, {ID: "12", Author: author}, {ID: "13", Author: &discordgo.User{ID: "5"}}}, nil
}

func (s *partialPurgeSession) ChannelMessagesBulkDelete(_ string, ids []string, _ ...discordgo.RequestOption) error {
	s.batches = append(s.batches, slices.Clone(ids))
	return errors.New("bulk delete rejected")
}

func (s *partialPurgeSession) ChannelMessageDelete(_, id string, _ ...discordgo.RequestOption) error {
	s.individual = append(s.individual, id)
	if id == "12" {
		return errors.New("individual delete rejected")
	}
	return nil
}

func TestKickAndPurgeCountsOnlyConfirmedDeletes(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{cases: NewCaseStore(dir), GuildConfig: map[string]*Config{"2": {LogChannelID: "staff"}}}
	msg := &discordgo.Message{ID: "10", GuildID: "2", ChannelID: "c", Author: &discordgo.User{ID: "4"}}
	s := &partialPurgeSession{}
	result := m.KickAndPurge(s, msg, "Scam")

	if !slices.Equal(s.reads, []string{"hidden:100:::", "c:100:::"}) {
		t.Fatalf("unexpected channel reads: %v", s.reads)
	}
	if s.kicks != 1 || len(s.batches) != 1 || !slices.Equal(s.batches[0], []string{"11", "12"}) {
		t.Fatalf("kicks=%d bulk deletes=%v", s.kicks, s.batches)
	}
	// The triggering message is removed separately, before the purge.
	if !slices.Equal(s.individual, []string{"10", "11", "12"}) {
		t.Fatalf("individual deletes=%v", s.individual)
	}
	if s.sends != 1 || s.noticeChannel != "staff" || s.notice == nil || len(s.notice.Embeds) != 1 {
		t.Fatal("expected one staff notice")
	}
	c, err := NewCaseStore(dir).Get(msg.GuildID, msg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Kick != Applied || result.Kick != Applied {
		t.Fatalf("expected confirmed kick despite incomplete purge: returned %q, reopened %q", result.Kick, c.Kick)
	}
	wantPurge := PurgeResult{ChannelsExamined: 1, ChannelsUnchecked: 1, MessagesExamined: 3, MemberMessages: 2, DeletesConfirmed: 1, DeletesUnconfirmed: 1}
	if result.Purge == nil || *result.Purge != wantPurge {
		t.Fatalf("returned purge = %+v, want %+v", result.Purge, wantPurge)
	}
	if c.Purge == nil || *c.Purge != wantPurge {
		t.Fatalf("reopened purge = %+v, want %+v", c.Purge, wantPurge)
	}
	for source, text := range map[string]string{"staff notice": s.notice.Embeds[0].Description, "saved case": c.Result} {
		const want = "Purga incompleta. Canales de texto examinados: 1; sin comprobar: 1. Mensajes examinados: 3 (hasta 100 por canal); del miembro: 2. Borrados confirmados: 1; sin confirmar: 1."
		if !strings.Contains(text, want) {
			t.Errorf("%s: %q", source, text)
		}
	}
}

func TestMatchAuditRequiresUniqueActionTargetAndTime(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	action := discordgo.AuditLogActionRoleUpdate
	id := func(t time.Time) string { return fmt.Sprint((t.UnixMilli() - 1420070400000) << 22) }
	entry := func(target string, at time.Time) *discordgo.AuditLogEntry {
		return &discordgo.AuditLogEntry{ID: id(at), TargetID: target, UserID: "moderator", ActionType: &action}
	}
	good := entry("role", now)
	if MatchAuditEntry([]*discordgo.AuditLogEntry{entry("other", now), entry("role", now.Add(-time.Minute)), good}, action, "role", now) != good {
		t.Fatal("unique matching entry not found")
	}
	if MatchAuditEntry([]*discordgo.AuditLogEntry{good, entry("role", now)}, action, "role", now) != nil {
		t.Fatal("ambiguous entries attributed")
	}
	other := discordgo.AuditLogActionRoleDelete
	if MatchAuditEntry([]*discordgo.AuditLogEntry{good}, other, "role", now) != nil {
		t.Fatal("wrong action attributed")
	}
}
