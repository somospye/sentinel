package automod

import (
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestAnalyzeMessageSpamFilterPrecedesMassMention(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, reason string
		timeouts             int
	}{
		{"mentions alone", "hola", "Mass Mention", 1},
		{"mentions with spam link", "https://example.click", "Spam Filter", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Manager{SpamFilters: SpamFilterList, cases: NewCaseStore(t.TempDir())}
			msg := &discordgo.Message{ID: "1", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "4"}, Content: tc.prefix}
			for _, id := range []string{"10", "11", "12", "13", "14", "15"} {
				msg.Mentions = append(msg.Mentions, &discordgo.User{ID: id})
				msg.Content += " <@" + id + ">"
			}
			s := &actionSession{}
			m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
			if s.deletes != 1 || s.timeouts != tc.timeouts {
				t.Errorf("deletes=%d timeouts=%d; want 1 and %d", s.deletes, s.timeouts, tc.timeouts)
			}
			c, err := m.GetCase(msg.GuildID, msg.ID)
			if err != nil || c.Reason != tc.reason {
				t.Fatalf("recorded reason=%q err=%v; want %q", c.Reason, err, tc.reason)
			}
		})
	}
}

func TestRepeatedPostsExpireAtFiveSeconds(t *testing.T) {
	start := time.Unix(0, 0)
	for _, tc := range []struct {
		age      time.Duration
		wantSpam bool
	}{{4999 * time.Millisecond, true}, {5 * time.Second, false}} {
		t.Run(tc.age.String(), func(t *testing.T) {
			m := &Manager{messageHistory: make(map[string][]messageEntry)}
			for range 2 {
				if m.isSpamming("a", "u", "hola", start) {
					t.Fatal("fewer than three identical posts triggered spam")
				}
			}
			if got := m.isSpamming("a", "u", "hola", start.Add(tc.age)); got != tc.wantSpam {
				t.Fatalf("third identical post at %s: spam=%t, want %t", tc.age, got, tc.wantSpam)
			}
		})
	}
}

func TestFrequencyIsPerGuildAndEmptyTextIsNotARepeat(t *testing.T) {
	now := time.Unix(0, 0)
	m := &Manager{messageHistory: make(map[string][]messageEntry)}
	for n := 0; n < 4; n++ {
		if m.isSpamming("a", "u", "", now) {
			t.Fatal("attachments counted as repeated text")
		}
	}
	if m.isSpamming("b", "u", "", now) {
		t.Fatal("activity leaked across guilds")
	}
	if !m.isSpamming("a", "u", "", now) {
		t.Fatal("five posts still trigger rate limit")
	}
}
func TestSpamEditIsModeratedOnceWithoutCountingAnotherPost(t *testing.T) {
	m := &Manager{
		SpamFilters: SpamFilterList, cases: NewCaseStore(t.TempDir()),
		messageHistory: make(map[string][]messageEntry), LastActivity: make(map[string]time.Time),
	}
	s := &actionSession{}
	original := discordgo.Message{ID: "1", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "4"}, Content: "hola"}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: &original})
	if s.deletes != 0 || len(m.messageHistory["2:4"]) != 1 {
		t.Fatalf("innocuous post: deletes=%d posts=%d", s.deletes, len(m.messageHistory["2:4"]))
	}

	edited := original
	edited.Content += " https://example.click"
	at := time.Unix(100, 0).UTC()
	edited.EditedTimestamp = &at
	update := &discordgo.MessageUpdate{Message: &edited}
	for delivery := 1; delivery <= 2; delivery++ {
		m.AnalyzeMessageEdit(s, update)
		cases, err := m.ListCases(original.GuildID, "", false)
		if err != nil || len(cases) != 1 || cases[0].ID != original.ID || cases[0].Reason != "Spam Filter" {
			t.Fatalf("edit delivery %d: cases=%+v err=%v", delivery, cases, err)
		}
		if posts := len(m.messageHistory["2:4"]); posts != 1 || s.deletes != 1 {
			t.Fatalf("edit delivery %d: posts=%d deletes=%d; want one each", delivery, posts, s.deletes)
		}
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
