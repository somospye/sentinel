package automod

import (
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func coverageManager(t *testing.T) *Manager {
	return &Manager{Scanner: fixtureScanner{}, cases: NewCaseStore(t.TempDir()), GuildConfig: map[string]*Config{"2": {}}, messageHistory: map[string][]messageEntry{}}
}
func coverageMessage(url string) *discordgo.Message {
	return &discordgo.Message{ID: "1", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "4"}, Attachments: []*discordgo.MessageAttachment{{ID: "5", ContentType: "image/png", URL: url}}}
}
func TestImageCoverageCreateAndEdit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { png.Encode(w, image.NewGray(image.Rect(0, 0, 2, 1))) }))
	defer server.Close()
	for _, tc := range []struct {
		name   string
		edit   bool
		member *discordgo.Member
	}{
		{"sin datos", false, nil},
		{"miembro antiguo", false, &discordgo.Member{JoinedAt: time.Now().Add(-60 * 24 * time.Hour)}},
		{"alta reciente", false, &discordgo.Member{JoinedAt: time.Now().Add(-time.Hour)}},
		{"edición", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := coverageManager(t)
			s := &actionSession{}
			msg := coverageMessage(server.URL)
			msg.Member = tc.member
			if tc.edit {
				m.AnalyzeMessageEdit(s, &discordgo.MessageUpdate{Message: msg})
			} else {
				m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
			}
			m.imageJobs.stop()
			c, err := m.GetCase("2", "1")
			if err != nil || c.Reason != ScamImageReason {
				t.Fatalf("case=%+v error=%v", c, err)
			}
			if s.kicks != 1 || c.Kick != Applied || c.Status != "closed" || s.deletes == 0 {
				t.Errorf("expected immediate kick and deletion, got %+v, kick calls=%d, delete calls=%d", c, s.kicks, s.deletes)
			}
		})
	}
}
