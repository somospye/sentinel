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
		messageHistory: make(map[string][]messageEntry),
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
	if s.sends != 1 || s.noticeChannel != "staff" || s.notice == nil || !strings.Contains(s.notice.Content, "Aviso de moderación: capacidad agotada") {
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

type scoreClassifier struct {
	hit   bool
	score float32
}

func (c scoreClassifier) Classify(image.Image) (bool, float32, error) { return c.hit, c.score, nil }
func (scoreClassifier) Close()                                        {}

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
		Scanner:     fixtureScanner{}, SpamFilters: SpamFilterList, cases: NewCaseStore(t.TempDir()),
		messageHistory: make(map[string][]messageEntry),
	}
	s := &actionSession{}
	user := &discordgo.User{ID: "4"}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: &discordgo.Message{
		ID: "1", GuildID: "2", ChannelID: "3", Author: user,
		Attachments: []*discordgo.MessageAttachment{{ContentType: "image/png", URL: server.URL}},
	}})
	m.imageJobs.active.Wait()
	if s.sends != 1 || s.noticeChannel != "staff" || s.notice == nil || !strings.Contains(s.notice.Content, "Aviso de moderación: modelo NSFW no disponible") {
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

func TestScamMatchDoesNotOverrideIndependentNSFWAction(t *testing.T) {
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
			m := &Manager{Scanner: fixtureScanner{}, NSFW: classifier, cases: NewCaseStore(t.TempDir()), GuildConfig: map[string]*Config{"2": {NSFWDetection: true, LogChannelID: "staff"}}, messageHistory: make(map[string][]messageEntry)}
			msg := &discordgo.Message{ID: "1", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "4"}}
			for _, kind := range order {
				msg.Attachments = append(msg.Attachments, &discordgo.MessageAttachment{ContentType: "image/png", URL: server.URL + "/" + kind})
			}
			s := &actionSession{}
			m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
			m.imageJobs.stop()
			c, err := m.GetCase(msg.GuildID, msg.ID)
			if err != nil || c.Kick != "" || c.Timeout != Applied || c.Reason != "Contenido NSFW" {
				t.Fatalf("want only the independent NSFW action, got %+v (err=%v)", c, err)
			}
			if s.kicks != 0 || s.timeouts != 1 || s.deletes != 1 {
				t.Fatalf("unexpected actions: deletes=%d timeouts=%d kicks=%d", s.deletes, s.timeouts, s.kicks)
			}
			if s.sends != 1 || s.noticeChannel != "staff" || s.notice == nil || len(s.notice.Files) != 1 || s.notice.Embeds[0].Image == nil {
				t.Fatalf("expected one NSFW log notice with evidence, got sends=%d channel=%q notice=%+v", s.sends, s.noticeChannel, s.notice)
			}
		})
	}
}

func TestNSFWCensorsAndLogsEvenForLegacySingleImage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := png.Encode(w, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	classifier := &fixtureClassifier{}
	m := &Manager{
		Scanner: fixtureScanner{}, NSFW: classifier, cases: NewCaseStore(t.TempDir()),
		GuildConfig:    map[string]*Config{"2": {NSFWDetection: true, LogChannelID: "staff"}},
		messageHistory: make(map[string][]messageEntry),
	}
	msg := &discordgo.Message{ID: "1", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "4"},
		Member:      &discordgo.Member{JoinedAt: time.Now().Add(-60 * 24 * time.Hour)},
		Attachments: []*discordgo.MessageAttachment{{ContentType: "image/png", URL: server.URL}},
	}
	s := &actionSession{}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
	m.imageJobs.stop()
	c, err := m.GetCase("2", "1")
	if err != nil || c.Deletion != Applied || c.Timeout != Applied || c.Kick != "" {
		t.Fatalf("want censored message and timeout, got %+v (err=%v)", c, err)
	}
	if s.deletes != 1 || s.timeouts != 1 || s.kicks != 0 {
		t.Fatalf("unexpected actions: deletes=%d timeouts=%d kicks=%d", s.deletes, s.timeouts, s.kicks)
	}
	if s.sends != 1 || s.noticeChannel != "staff" || s.notice == nil || len(s.notice.Embeds) != 1 || !strings.Contains(s.notice.Embeds[0].Description, "Contenido NSFW") {
		t.Fatalf("expected a NSFW log notice, got sends=%d channel=%q notice=%+v", s.sends, s.noticeChannel, s.notice)
	}
	if len(s.notice.Files) != 1 || s.notice.Files[0].Name != "evidence.jpg" || s.notice.Embeds[0].Image == nil {
		t.Fatalf("expected pixelated NSFW evidence in the log, got files=%d", len(s.notice.Files))
	}
}

func TestNSFWCensorsAboveThreshold(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := png.Encode(w, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	for _, tc := range []struct {
		name       string
		score      float32
		wantCensor bool
	}{
		{"below", 0.69, false},
		{"threshold", 0.7, true},
		{"above", 0.9, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Manager{
				Scanner: fixtureScanner{}, NSFW: scoreClassifier{hit: tc.score >= 0.5, score: tc.score}, cases: NewCaseStore(t.TempDir()),
				GuildConfig:    map[string]*Config{"2": {NSFWDetection: true, LogChannelID: "staff"}},
				messageHistory: make(map[string][]messageEntry),
			}
			s := &actionSession{}
			m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: coverageMessage(server.URL)})
			m.imageJobs.stop()
			c, err := m.GetCase("2", "1")
			if tc.wantCensor {
				if err != nil || c.Deletion != Applied || c.Timeout != Applied || c.Kick != "" {
					t.Fatalf("NSFW score %.2f was not censored: %+v (err=%v)", tc.score, c, err)
				}
				if s.deletes != 1 || s.timeouts != 1 || s.kicks != 0 || s.sends != 1 {
					t.Fatalf("unexpected actions: deletes=%d timeouts=%d kicks=%d sends=%d", s.deletes, s.timeouts, s.kicks, s.sends)
				}
				return
			}
			if err != nil || !c.ReviewOnly || c.Status != "pending" || !strings.Contains(c.Reason, "SEXUAL") {
				t.Fatalf("NSFW score %.2f should stay in review: %+v (err=%v)", tc.score, c, err)
			}
			if s.deletes != 0 || s.timeouts != 0 || s.kicks != 0 {
				t.Fatalf("below-threshold score was sanctioned: deletes=%d timeouts=%d kicks=%d", s.deletes, s.timeouts, s.kicks)
			}
		})
	}
}

func TestScamMatchDoesNotEscalateSpamDeletion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := png.Encode(w, image.NewGray(image.Rect(0, 0, 2, 1))); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	m := &Manager{
		Scanner: fixtureScanner{}, cases: NewCaseStore(t.TempDir()),
		GuildConfig: map[string]*Config{"2": {DeepSeekScam: true}}, SpamFilters: SpamFilterList,
		messageHistory: make(map[string][]messageEntry),
		checkScam: func(image.Image) (string, error) {
			t.Error("unexpected external check for a message already blocked by text")
			return "clear", nil
		},
	}
	msg := coverageMessage(server.URL)
	msg.Content = "https://example.click"
	s := &actionSession{}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
	m.imageJobs.stop()
	c, err := m.GetCase("2", "1")
	if err != nil || c.Reason != "Spam Filter" || c.Deletion != Applied || c.Kick != "" {
		t.Fatalf("want only spam deletion, got %+v (err=%v)", c, err)
	}
	if s.kicks != 0 || s.deletes != 1 || s.timeouts != 0 {
		t.Fatalf("unexpected actions: deletes=%d timeouts=%d kicks=%d", s.deletes, s.timeouts, s.kicks)
	}
}

type fixtureGraphic visualScores

func (g fixtureGraphic) classify(image.Image) (visualScores, error) { return visualScores(g), nil }
func (fixtureGraphic) Close()                                       {}

func TestGoreCloseCallIsNotReviewed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := png.Encode(w, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	m := &Manager{
		Scanner: fixtureScanner{}, cases: NewCaseStore(t.TempDir()),
		GuildConfig: map[string]*Config{"2": {GoreDetection: true}}, messageHistory: make(map[string][]messageEntry),
		graphic: fixtureGraphic{"gore": 0.2373, "violence": 0.2341, "sensitive": 0.2186, "neutral": 0.2400},
	}
	s := &actionSession{}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: coverageMessage(server.URL)})
	m.imageJobs.stop()
	if _, err := m.GetCase("2", "1"); err == nil {
		t.Fatal("a score below the neutral control generated a review case")
	}
	if s.kicks+s.deletes+s.timeouts+s.sends != 0 {
		t.Fatalf("unexpected actions: %+v", s)
	}
}

func TestClearGoreIsReviewed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := png.Encode(w, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	m := &Manager{
		Scanner: fixtureScanner{}, cases: NewCaseStore(t.TempDir()),
		GuildConfig: map[string]*Config{"2": {GoreDetection: true}}, messageHistory: make(map[string][]messageEntry),
		graphic: fixtureGraphic{"gore": 0.27, "violence": 0.24, "sensitive": 0.30, "neutral": 0.22},
	}
	s := &actionSession{}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: coverageMessage(server.URL)})
	m.imageJobs.stop()
	c, err := m.GetCase("2", "1")
	if err != nil || !c.ReviewOnly || c.Status != "pending" || !strings.Contains(c.Reason, "GORE") {
		t.Fatalf("want a gore review case, got %+v (err=%v)", c, err)
	}
	if s.kicks+s.deletes+s.timeouts != 0 {
		t.Fatalf("unexpected actions: %+v", s)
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
