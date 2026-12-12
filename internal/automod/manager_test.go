package automod

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

type rejectedTimeoutSession struct {
	BotSession
	deletedID     string
	timeoutUserID string
	logChannel    string
	notice        *discordgo.MessageSend
}

func (s *rejectedTimeoutSession) ChannelMessageDelete(_, messageID string, _ ...discordgo.RequestOption) error {
	s.deletedID = messageID
	return nil
}

func (s *rejectedTimeoutSession) GuildMemberTimeout(_, userID string, _ *time.Time, _ ...discordgo.RequestOption) error {
	s.timeoutUserID = userID
	return errors.New("timeout rechazado")
}

func (s *rejectedTimeoutSession) ChannelMessageSendComplex(channelID string, data *discordgo.MessageSend, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	s.logChannel, s.notice = channelID, data
	return nil, nil
}

func TestTakeActionReportsRejectedTimeout(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{cases: NewCaseStore(dir), GuildConfig: map[string]*Config{"2": {LogChannelID: "mod-log"}}}
	msg := &discordgo.Message{ID: "1", ChannelID: "3", GuildID: "2", Author: &discordgo.User{ID: "4"}}
	s := &rejectedTimeoutSession{}

	result := m.TakeAction(s, msg, "Spam", "", time.Minute, nil)

	if s.deletedID != msg.ID || s.timeoutUserID != msg.Author.ID {
		t.Fatalf("mensaje borrado: %q; usuario para aislamiento: %q", s.deletedID, s.timeoutUserID)
	}
	if s.logChannel != "mod-log" || s.notice == nil || len(s.notice.Embeds) != 1 {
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
