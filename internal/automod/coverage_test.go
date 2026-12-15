package automod

import (
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func coverageManager(t *testing.T) *Manager {
	return &Manager{Scanner: fixtureScanner{}, cases: NewCaseStore(t.TempDir()), GuildConfig: map[string]*Config{"2": {ReviewImages: true}}, messageHistory: map[string][]messageEntry{}}
}
func coverageMessage(url string) *discordgo.Message {
	return &discordgo.Message{ID: "1", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "4"}, Attachments: []*discordgo.MessageAttachment{{ID: "5", ContentType: "image/png", URL: url}}}
}
func TestImageCoverageCreateAndEdit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { png.Encode(w, image.NewGray(image.Rect(0, 0, 2, 1))) }))
	defer server.Close()
	for _, tc := range []struct {
		name     string
		edit     bool
		member   *discordgo.Member
		wantKick bool
	}{
		{"sin datos", false, nil, false},
		{"miembro antiguo", false, &discordgo.Member{JoinedAt: time.Now().Add(-60 * 24 * time.Hour)}, false},
		{"alta reciente", false, &discordgo.Member{JoinedAt: time.Now().Add(-time.Hour)}, true},
		{"edición", true, nil, false},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "config_activity.json")
		const legacy = `{"4":"2025-01-01T00:00:00Z"}`
		if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
			t.Fatal(err)
		}
		m := NewManager(filepath.Join(dir, "config.json"))
		old := m.Scanner
		m.Scanner = fixtureScanner{}
		s := &actionSession{}
		msg := coverageMessage(server.URL)
		msg.Member = tc.member
		if tc.edit {
			m.AnalyzeMessageEdit(s, &discordgo.MessageUpdate{Message: msg})
		} else {
			m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
		}
		m.imageJobs.stop()
		m.Scanner = old
		m.CloseImages()
		if b, err := os.ReadFile(path); err != nil || string(b) != legacy {
			t.Fatalf("legacy file changed: %s, %v", b, err)
		}
		c, err := m.GetCase("2", "1")
		if err != nil || c.Reason != ScamImageReason {
			t.Fatalf("%s: case=%+v error=%v", tc.name, c, err)
		}
		if tc.wantKick {
			if s.kicks != 1 || c.Kick != Applied {
				t.Errorf("%s: %+v", tc.name, c)
			}
		} else if !c.ReviewOnly || c.Status != "pending" || s.kicks+s.deletes+s.channelLists != 0 {
			t.Errorf("%s: expected review without sanctions, got %+v", tc.name, c)
		}
	}
}
