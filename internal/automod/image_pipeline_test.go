package automod

import (
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestAnalyzeMessageAtImageCapacityNotifiesWithoutSanction(t *testing.T) {
	m := &Manager{
		GuildConfig:    map[string]*Config{"guild": {LogChannelID: "staff"}},
		messageHistory: make(map[string][]messageEntry), LastActivity: make(map[string]time.Time),
	}
	for range 2 {
		if !m.imageJobs.admit() {
			t.Fatal("could not occupy an image slot")
		}
		defer m.imageJobs.done()
	}
	m.imageJobs.waiting = 16 // Both slots and the waiting queue are full.
	msg := &discordgo.Message{ID: "message", GuildID: "guild", ChannelID: "chat", Author: &discordgo.User{ID: "user"},
		Attachments: []*discordgo.MessageAttachment{{Filename: "photo.png", ContentType: "image/png"}},
	}
	s := &actionSession{}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
	if s.sends != 1 || s.noticeChannel != "staff" || s.notice == nil || !strings.Contains(s.notice.Content, "Imagen no analizada: capacidad agotada") {
		t.Errorf("expected one capacity notice in staff, got sends=%d channel=%q notice=%+v", s.sends, s.noticeChannel, s.notice)
	}
	if s.deletes != 0 || s.timeouts != 0 || s.kicks != 0 {
		t.Errorf("unexpected sanctions: deletes=%d timeouts=%d kicks=%d", s.deletes, s.timeouts, s.kicks)
	}
}

// The two synthetic PNGs identify the detector result by width; no model or Discord connection is needed.
type fixtureScanner struct{ ImageScanner }

func (fixtureScanner) CompareGuild(_ string, img image.Image) (bool, error) {
	return img.Bounds().Dx() == 2, nil
}

type fixtureClassifier struct{ hits int }

func (c *fixtureClassifier) Classify(img image.Image) (bool, float32, error) {
	if img.Bounds().Dx() == 1 {
		c.hits++
		return true, 1, nil
	}
	return false, 0, nil
}
func (*fixtureClassifier) Close() {}

func TestMissingNSFWModelWarnsWithoutDisablingTextModeration(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// A one-pixel PNG decodes successfully and does not match fixtureScanner.
		if err := png.Encode(w, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	m := &Manager{
		GuildConfig: map[string]*Config{"2": {NSFWDetection: true, LogChannelID: "staff"}},
		Scanner:     fixtureScanner{}, SpamFilters: SpamFilterList,
		messageHistory: make(map[string][]messageEntry), LastActivity: make(map[string]time.Time),
	}
	s := &actionSession{}
	user := &discordgo.User{ID: "4"}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: &discordgo.Message{
		ID: "1", GuildID: "2", ChannelID: "3", Author: user,
		Attachments: []*discordgo.MessageAttachment{{ContentType: "image/png", URL: server.URL}},
	}})
	m.imageJobs.active.Wait()
	if s.sends != 1 || s.noticeChannel != "staff" || s.notice == nil || !strings.Contains(s.notice.Content, "Imagen no analizada: modelo NSFW no disponible") {
		t.Fatalf("expected one missing-model notice in staff, got sends=%d channel=%q notice=%+v", s.sends, s.noticeChannel, s.notice)
	}
	if s.deletes != 0 || s.timeouts != 0 || s.kicks != 0 {
		t.Fatalf("image triggered sanctions: deletes=%d timeouts=%d kicks=%d", s.deletes, s.timeouts, s.kicks)
	}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: &discordgo.Message{
		ID: "5", GuildID: "2", ChannelID: "3", Author: user, Content: "https://example.click",
	}})
	if s.deletes != 1 || s.timeouts != 0 || s.kicks != 0 {
		t.Fatalf("expected spam link deletion only, got deletes=%d timeouts=%d kicks=%d", s.deletes, s.timeouts, s.kicks)
	}
}

func TestScamReviewPrecedesNSFW(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		width := 1
		if r.URL.Path == "/scam" {
			width = 2
		}
		if err := png.Encode(w, image.NewGray(image.Rect(0, 0, width, 1))); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	for _, order := range [][]string{{"nsfw", "scam"}, {"scam", "nsfw"}} {
		t.Run(strings.Join(order, "_then_"), func(t *testing.T) {
			classifier := &fixtureClassifier{}
			m := &Manager{Scanner: fixtureScanner{}, NSFW: classifier, cases: NewCaseStore(t.TempDir()), GuildConfig: map[string]*Config{"2": {NSFWDetection: true, ReviewImages: true}}, messageHistory: make(map[string][]messageEntry), LastActivity: make(map[string]time.Time)}
			msg := &discordgo.Message{ID: "1", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "4"}}
			for _, kind := range order {
				msg.Attachments = append(msg.Attachments, &discordgo.MessageAttachment{ContentType: "image/png", URL: server.URL + "/" + kind})
			}
			s := &actionSession{}
			m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
			m.imageJobs.stop()
			if order[0] == "nsfw" && classifier.hits != 1 {
				t.Fatal("NSFW fixture was not classified before the scam match")
			}
			cases, err := m.ListCases(msg.GuildID, "", false)
			if err != nil || len(cases) != 1 || cases[0].ID != msg.ID || cases[0].Status != "pending" || cases[0].Reason != ScamImageReason {
				t.Fatalf("want one pending scam case, got %+v (err=%v)", cases, err)
			}
			if s.deletes != 0 || s.timeouts != 0 || s.kicks != 0 {
				t.Fatalf("unexpected sanctions: deletes=%d timeouts=%d kicks=%d", s.deletes, s.timeouts, s.kicks)
			}
		})
	}
}

func TestImageJobsBoundAndDrain(t *testing.T) {
	var j imageJobs
	if !j.admit() || !j.admit() || j.admit() {
		t.Fatal("bad concurrency bound")
	}
	done := make(chan struct{})
	go func() { j.stop(); close(done) }()
	select {
	case <-done:
		t.Fatal("stop did not wait")
	case <-time.After(20 * time.Millisecond):
	}
	j.done()
	j.done()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stop did not drain")
	}
	if j.admit() {
		t.Fatal("admitted after stop")
	}
}
