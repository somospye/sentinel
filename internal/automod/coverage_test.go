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

type alertSession struct{ actionSession }

func (s *alertSession) ChannelMessageSendComplex(channel string, data *discordgo.MessageSend, opts ...discordgo.RequestOption) (*discordgo.Message, error) {
	_, err := s.actionSession.ChannelMessageSendComplex(channel, data, opts...)
	return &discordgo.Message{ChannelID: channel, ID: "8"}, err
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
			m.GuildConfig["2"].LogChannelID = "7"
			s := &alertSession{}
			msg := coverageMessage(server.URL)
			msg.Member = tc.member
			if tc.edit {
				at := time.Now()
				msg.EditedTimestamp = &at
				m.AnalyzeMessageEdit(s, &discordgo.MessageUpdate{Message: msg})
			} else {
				m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
			}
			m.imageJobs.stop()
			c, err := m.GetCase("2", "1")
			if err != nil || c.Reason != ScamImageReason || !c.ReviewOnly || c.Status != "pending" {
				t.Fatalf("case=%+v error=%v", c, err)
			}
			if tc.edit && !c.EditedAt.Equal(*msg.EditedTimestamp) {
				t.Fatalf("lost edit timestamp: %v", c.EditedAt)
			}
			if s.kicks+s.deletes+s.timeouts+s.channelLists != 0 || c.Purge != nil {
				t.Errorf("reference match triggered sanctions: %+v", s)
			}
			if s.sends != 1 || s.noticeChannel != "7" || len(s.notice.Files) != 0 || len(s.notice.Components) != 1 {
				t.Errorf("expected one review notice without evidence: %+v", s.notice)
			}
		})
	}
}

func TestReferenceReviewTracksEditsAcrossRestart(t *testing.T) {
	m, s := coverageManager(t), &alertSession{}
	m.GuildConfig["2"].LogChannelID = "7"
	match := func(at *time.Time) Case {
		msg := coverageMessage("")
		msg.EditedTimestamp = at
		m.beginImages(msg.GuildID, Config{}, 1)
		m.resolve(s, msg, imagePolicy{}, []scan{{scam: true}})
		c, err := m.GetCase("2", "1")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first := match(nil)
	now := time.Now()
	edited := match(&now)
	if _, err := m.CloseReferenceCase("2", "1", "5", first.Revision()); err == nil || m.DiscardCase("2", "1", "5") == nil {
		t.Fatal("old button closed an edited case")
	}
	closed, err := m.CloseReferenceCase("2", "1", "6", edited.Revision())
	if err != nil || closed.AlertChannelID != "7" || closed.AlertID != "8" {
		t.Fatalf("close returned %+v, err=%v", closed, err)
	}
	m.cases = NewCaseStore(m.cases.dir)
	if match(nil).Status != "closed" || match(&now).Reviewer != "6" || s.sends != 1 {
		t.Fatal("replay reopened the case or sent another alert")
	}
	later := now.Add(time.Second)
	if match(&later).Status != "pending" || s.sends != 2 {
		t.Fatal("new edit did not open a fresh review")
	}
}
