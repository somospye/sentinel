package automod

import (
	"github.com/bwmarrin/discordgo"
	"testing"
	"time"
)

func TestFrequencyIsPerGuildAndEmptyTextIsNotARepeat(t *testing.T) {
	m := &Manager{messageHistory: make(map[string][]messageEntry)}
	for n := 0; n < 4; n++ {
		if m.isSpamming("a", "u", "") {
			t.Fatal("attachments counted as repeated text")
		}
	}
	if m.isSpamming("b", "u", "") {
		t.Fatal("activity leaked across guilds")
	}
	if !m.isSpamming("a", "u", "") {
		t.Fatal("five posts still trigger rate limit")
	}
}
func TestDuplicateCreateAndPartialEdit(t *testing.T) {
	m := &Manager{messageHistory: make(map[string][]messageEntry), LastActivity: make(map[string]time.Time)}
	msg := &discordgo.Message{ID: "1", GuildID: "a", Author: &discordgo.User{ID: "u"}, Content: "hola"}
	s := &rejectedTimeoutSession{}
	for n := 0; n < 5; n++ {
		m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
	}
	m.AnalyzeMessageEdit(s, &discordgo.MessageUpdate{Message: &discordgo.Message{ID: "1", GuildID: "a"}})
	if got := len(m.messageHistory["a:u"]); got != 1 {
		t.Fatalf("historial contiene %d publicaciones", got)
	}
}
