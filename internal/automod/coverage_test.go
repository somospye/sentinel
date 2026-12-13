package automod

import (
	"github.com/bwmarrin/discordgo"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func coverageManager(t *testing.T) *Manager {
	return &Manager{Scanner: fixtureScanner{}, cases: NewCaseStore(t.TempDir()), GuildConfig: map[string]*Config{"2": {ReviewImages: true}}, messageHistory: map[string][]messageEntry{}, LastActivity: map[string]time.Time{"2:4": time.Now()}}
}
func coverageMessage(url string) *discordgo.Message {
	return &discordgo.Message{ID: "1", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "4"}, Attachments: []*discordgo.MessageAttachment{{ID: "5", ContentType: "image/png", URL: url}}}
}
func TestImageCoverageCreateAndEdit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { png.Encode(w, image.NewGray(image.Rect(0, 0, 2, 1))) }))
	defer server.Close()
	for _, edit := range []bool{false, true} {
		m := coverageManager(t)
		m.GuildConfig["2"].ReviewImages = false
		s := &actionSession{}
		msg := coverageMessage(server.URL)
		if edit {
			m.AnalyzeMessageEdit(s, &discordgo.MessageUpdate{Message: msg})
		} else {
			m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
		}
		m.imageJobs.stop()
		c, err := m.GetCase("2", "1")
		if err != nil || !c.ReviewOnly || c.Status != "pending" || c.Reason != ScamImageReason || s.kicks != 0 {
			t.Errorf("edit=%t case=%+v error=%v", edit, c, err)
		}
	}
}
