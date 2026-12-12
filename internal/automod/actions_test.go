package automod

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

type actionSession struct {
	BotSession
	deleteErr, kickErr, timeoutErr, sendErr, channelsErr, messagesErr error
	deletes, kicks, timeouts, sends                                   int
	noticeChannel                                                     string
	notice                                                            *discordgo.MessageSend
}

func (s *actionSession) ChannelMessageDelete(_, _ string, _ ...discordgo.RequestOption) error {
	s.deletes++
	return s.deleteErr
}
func (s *actionSession) GuildMemberDelete(_, _ string, _ ...discordgo.RequestOption) error {
	s.kicks++
	return s.kickErr
}
func (s *actionSession) GuildMemberTimeout(_, _ string, _ *time.Time, _ ...discordgo.RequestOption) error {
	s.timeouts++
	return s.timeoutErr
}
func (s *actionSession) GuildChannels(_ string, _ ...discordgo.RequestOption) ([]*discordgo.Channel, error) {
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

func TestActionPartialAndNotificationFailure(t *testing.T) {
	m := &Manager{GuildConfig: map[string]*Config{"g": {LogChannelID: "log"}}}
	msg := &discordgo.Message{ID: "m", GuildID: "g", ChannelID: "c", Author: &discordgo.User{ID: "u"}}
	s := &actionSession{deleteErr: errors.New("delete"), sendErr: errors.New("send")}
	got := m.TakeAction(s, msg, "Spam", "sensitive detail", time.Minute, []byte("sensitive image"))
	if !strings.Contains(got, "Mensaje no eliminado") || !strings.Contains(got, "Aislamiento aplicado") {
		t.Fatal(got)
	}
	if s.deletes != 1 || s.timeouts != 1 || s.sends != 1 {
		t.Fatalf("retries: %+v", s)
	}
	if strings.Contains(s.notice.Embeds[0].Description, "sensitive") || len(s.notice.Files) != 0 {
		t.Fatal("notice contains sensitive evidence")
	}
}

func TestKickFailureAndIncompletePurge(t *testing.T) {
	m := &Manager{GuildConfig: map[string]*Config{"g": {LogChannelID: "log"}}}
	msg := &discordgo.Message{ID: "m", GuildID: "g", ChannelID: "c", Author: &discordgo.User{ID: "u"}}
	s := &actionSession{kickErr: errors.New("kick")}
	got := m.KickAndPurge(s, msg, "Scam", "", nil)
	if !strings.Contains(got, "Expulsión no aplicada") || !strings.Contains(got, "Purga no intentada") || s.sends != 1 {
		t.Fatal(got)
	}
	s = &actionSession{messagesErr: errors.New("fetch")}
	got = m.KickAndPurge(s, msg, "Scam", "", nil)
	if !strings.Contains(got, "Expulsión aplicada") || !strings.Contains(got, "Purga incompleta") {
		t.Fatal(got)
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
