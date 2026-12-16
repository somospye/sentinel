package automod

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestPartialEditRecoversIdentityForManualReview(t *testing.T) {
	m := coverageManager(t)
	s := &actionSession{}
	before := coverageMessage("")
	before.Attachments = nil
	edit := &discordgo.Message{ID: "1", ChannelID: "3", GuildID: "2", Content: "comparte tu contraseña"}
	m.AnalyzeMessageEdit(s, &discordgo.MessageUpdate{Message: edit, BeforeUpdate: before})
	c, err := m.GetCase("2", "1")
	if err != nil || !c.ReviewOnly || c.UserID != "4" || edit.Author != nil {
		t.Fatalf("case=%+v, %v", c, err)
	}
	if m.ConfirmCase(s, "2", "1", "8") == nil || s.kicks != 0 {
		t.Fatal("review granted kick")
	}
}

func TestAnimatedImageIsNotClearedByFirstFrame(t *testing.T) {
	frame := image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.White, color.Black})
	for _, n := range []int{1, 2} {
		var b bytes.Buffer
		frames := []*image.Paletted{frame, frame}
		if err := gif.EncodeAll(&b, &gif.GIF{Image: frames[:n], Delay: make([]int, n)}); err != nil {
			t.Fatal(err)
		}
		if _, err := decodeBoundedImage(b.Bytes()); (err == nil) != (n == 1) {
			t.Errorf("frames=%d: %v", n, err)
		}
	}
}

func TestIncompletenessAndRetries(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		png.Encode(w, image.NewGray(image.Rect(0, 0, 1, 1)))
	}))
	defer server.Close()
	m := coverageManager(t)
	m.GuildConfig["2"] = &Config{GoreDetection: true}
	s := &actionSession{}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: coverageMessage(server.URL)})
	m.imageJobs.stop()
	c, err := m.GetCase("2", "1")
	status := m.ModerationStatus("2")
	if err != nil || !c.ReviewOnly || !strings.Contains(c.Reason, "ERROR") || calls.Load() != 2 || s.kicks+s.deletes+s.timeouts != 0 || !strings.Contains(status, "1/1 (100.0%)") || !strings.Contains(status, "0/1 (0.0%)") || !strings.Contains(status, "pendientes: 0") {
		t.Fatalf("%+v %v calls=%d %s", c, err, calls.Load(), status)
	}
}

func TestJournalRecoveryWithoutContent(t *testing.T) {
	m := coverageManager(t)
	m.configPath = filepath.Join(t.TempDir(), "config.json")
	msg := coverageMessage("https://example.invalid/private")
	msg.Content = "secret"
	path, err := m.beginJournal(msg, 2)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, []byte("secret")) || bytes.Contains(data, []byte("private")) {
		t.Fatal("journal privacy", err)
	}
	m.recoverReviews()
	m.recoverReviews()
	c, err := m.GetCase("2", "1")
	if err != nil || !c.ReviewOnly || c.Status != "pending" || !strings.Contains(c.Reason, "UNKNOWN") {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("journal not closed")
	}
}

func TestRiskSignalsAndCampaignIsolation(t *testing.T) {
	m := coverageManager(t)
	dir := t.TempDir()
	m.configPath = filepath.Join(dir, "config.json")
	if err := os.WriteFile(filepath.Join(dir, "scam-domains.txt"), []byte("ejemplo.invalid # test"), 0600); err != nil {
		t.Fatal(err)
	}
	m.loadReputation()
	for text, want := range map[string]bool{
		"https://a.ejemplo.invalid/path":                     true,
		"https://otroejemplo.invalid":                        false,
		"Cómo almacenar una contraseña":                      false,
		"comparte tu contraseña":                             true,
		"claim your reward now https://test.invalid":         true,
		"Never share your password":                          false,
		"Don't send your private key":                        false,
		"Nunca compartas tu contraseña":                      false,
		"No debes enviar tu clave privada":                   false,
		"Never share your password. Send your recovery code": true,
		"Necesito que me envíes tu clave privada":            true,
	} {
		if (m.contentRisk(text) >= reviewThreshold) != want {
			t.Error(text)
		}
	}
	msg := coverageMessage("")
	msg.Content = "reclama el premio"
	now := time.Now()
	for _, step := range []struct {
		user, guild string
		want        bool
	}{{"4", "2", false}, {"4", "2", false}, {"5", "7", false}, {"5", "2", true}} {
		msg.Author.ID = step.user
		msg.GuildID = step.guild
		if (m.textRisk(msg, now) >= reviewThreshold) != step.want {
			t.Error(step)
		}
	}
	if m.textRisk(msg, now.Add(3*time.Minute)) >= reviewThreshold {
		t.Fatal("campaign did not expire")
	}
}

func TestFeedbackCorrectionAndIsolation(t *testing.T) {
	m := coverageManager(t)
	for _, kind := range []string{"fp", "fp", "fn"} {
		if err := m.RecordFeedback("2", "1", "4", kind); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.RecordFeedback("2", "bad", "4", "fn"); err == nil {
		t.Fatal("invalid ID accepted")
	}
	for _, g := range []string{"2", "3"} {
		fp, fn, err := m.feedbackCounts(g)
		if err != nil || fp != 0 || (g == "2") != (fn == 1) {
			t.Fatalf("%s: %d %d %v", g, fp, fn, err)
		}
	}
	if _, err := m.GetCase("2", "1"); err == nil {
		t.Fatal("report created a sanction")
	}
}

func TestCacheIsolationAndOCRCombination(t *testing.T) {
	m := coverageManager(t)
	calls := 0
	m.ocr = func(image.Image) (string, error) { calls++; return "reclama el premio", nil }
	img := image.NewGray(image.Rect(0, 0, 1, 1))
	cfg := Config{OCRDetection: true}
	r := m.scanImage("2", img, cfg)
	m.scanImage("2", img, cfg)
	m.scanImage("3", img, cfg)
	m.cache.invalidate()
	m.scanImage("2", img, cfg)
	if calls != 3 || r.ocrRisk >= reviewThreshold || r.ocrRisk == 0 {
		t.Fatalf("calls=%d %+v", calls, r)
	}
	m.beginImages("2", cfg, 1)
	m.resolve(&actionSession{}, coverageMessage(""), imagePolicy{cfg: cfg, risk: 2}, []scan{r})
	c, err := m.GetCase("2", "1")
	if err != nil || !c.ReviewOnly || !strings.Contains(c.Reason, "OCR") {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestIndependentGraphicPolicy(t *testing.T) {
	v := visualScores{"gore": 0.4, "violence": 0.3, "sensitive": 0.23, "neutral": 0.2}
	for cfg, want := range map[Config]string{{}: "", {GoreDetection: true}: "GORE", {ViolenceDetection: true}: "VIOLENCIA", {SensitiveDetection: true}: "SENSIBLE"} {
		if got := v.category(cfg); got != want {
			t.Errorf("config %+v: got %q, want %q", cfg, got, want)
		}
	}
	// A score close to the neutral control, including one slightly above it
	// but below the required margin, must not produce a visual label.
	for _, v := range []visualScores{
		{"gore": 0.2373, "violence": 0.2341, "sensitive": 0.2186, "neutral": 0.2400},
		{"gore": 0.219, "violence": 0.21, "sensitive": 0.20, "neutral": 0.20},
	} {
		cfg := Config{GoreDetection: true, ViolenceDetection: true, SensitiveDetection: true}
		if got := v.category(cfg); got != "" {
			t.Errorf("close call %+v produced %q", v, got)
		}
	}
	// Gore is reported even when another enabled category has a larger raw
	// similarity, as long as gore itself is above the neutral margin.
	v = visualScores{"gore": 0.25, "violence": 0.24, "sensitive": 0.30, "neutral": 0.22}
	if got := v.category(Config{GoreDetection: true, SensitiveDetection: true}); got != "GORE" {
		t.Fatalf("gore was hidden by a broader category: %q", got)
	}
}

func TestUnverifiedEditRevokesConfirmation(t *testing.T) {
	for _, session := range []BotSession{&actionSession{}, &partialReader{&actionSession{}, "9"}} {
		m := coverageManager(t)
		msg := coverageMessage("")
		m.review(nil, msg, ScamImageReason, false)
		now := time.Now()
		m.acceptEvent("2:1", "2:1", now)
		msg.Author = nil
		msg.Attachments = nil
		msg.Content = "edición sin identidad verificable"
		m.AnalyzeMessageEdit(session, &discordgo.MessageUpdate{Message: msg})
		c, err := m.GetCase("2", "1")
		if err != nil || !c.ReviewOnly || c.UserID != "4" || c.Status != "pending" {
			t.Errorf("previous case not restricted: %+v %v", c, err)
		}
		s := &actionSession{}
		if err := m.ConfirmCase(s, "2", "1", "8"); err == nil || s.kicks != 0 {
			t.Fatal("stale confirmation authorized a kick")
		}
	}
}

func TestTimestampOnlyEditRevokesConfirmation(t *testing.T) {
	m := coverageManager(t)
	msg := coverageMessage("")
	m.review(nil, msg, ScamImageReason, false)
	now := time.Now()
	msg.Author = nil
	msg.Attachments = nil
	msg.EditedTimestamp = &now
	m.AnalyzeMessageEdit(&actionSession{}, &discordgo.MessageUpdate{Message: msg})
	c, err := m.GetCase("2", "1")
	if err != nil || !c.ReviewOnly {
		t.Fatalf("timestamp-only edit still confirmable: %+v %v", c, err)
	}
}

func TestMissingSemanticModelNeverClearsOrSanctions(t *testing.T) {
	m := coverageManager(t)
	cfg := m.GuildConfig["2"]
	cfg.SemanticDetection = true
	msg := coverageMessage("")
	msg.Attachments = nil
	msg.Content = "hola"
	s := &actionSession{}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
	c, err := m.GetCase("2", "1")
	if err != nil || !c.ReviewOnly || c.Reason != semanticFailure || s.kicks != 0 {
		t.Fatalf("unexpected case %+v %v", c, err)
	}
	cfg.OCRDetection = true
	m.ocr = func(image.Image) (string, error) { return msg.Content, nil }
	r := m.infer("2", image.NewGray(image.Rect(0, 0, 2, 2)), *cfg)
	if r.failure != semanticFailure || r.complete["OCR"] {
		t.Fatalf("incomplete OCR was cleared: %+v", r)
	}
}

func TestRevisionCannotInheritKick(t *testing.T) {
	m := coverageManager(t)
	s := &actionSession{}
	msg := coverageMessage("")
	m.review(nil, msg, ScamImageReason, false)
	msg.Attachments = nil
	msg.Content = "mensaje editado"
	m.AnalyzeMessageEdit(s, &discordgo.MessageUpdate{Message: msg})
	if err := m.ConfirmCase(s, "2", "1", "8"); err == nil || s.kicks != 0 {
		t.Fatal("old confirmation applied to new edit")
	}
	if err := m.DiscardCase("2", "1", "8"); err != nil {
		t.Fatal(err)
	}
	msg.Content = "comparte tu contraseña"
	m.AnalyzeMessageEdit(s, &discordgo.MessageUpdate{Message: msg})
	c, err := m.GetCase("2", "1")
	if err != nil || !c.ReviewOnly || c.Status != "pending" || !strings.Contains(c.Reason, "texto") {
		t.Fatalf("case=%+v %v", c, err)
	}
}

func TestEditAfterDiscardedScamReview(t *testing.T) {
	m := coverageManager(t)
	msg := coverageMessage("")
	m.review(nil, msg, ScamImageReason, false)
	if err := m.DiscardCase("2", "1", "8"); err != nil {
		t.Fatal(err)
	}
	msg.Attachments = nil
	msg.Content = "comparte tu contraseña"
	m.AnalyzeMessageEdit(&actionSession{}, &discordgo.MessageUpdate{Message: msg})
	c, err := m.GetCase("2", "1")
	if err != nil || !c.ReviewOnly || c.Status != "pending" {
		t.Fatalf("case=%+v %v", c, err)
	}
}

func TestUnavailableGuildCatalog(t *testing.T) {
	m := coverageManager(t)
	m.Scanner = &CLIPScanner{guildErrors: map[string]error{"2": os.ErrPermission}}
	if !strings.Contains(m.ModerationStatus("2"), "scam: no disponible") || !strings.Contains(m.ModerationStatus("3"), "scam: listo") {
		t.Fatal("incorrect guild status")
	}
}

type partialReader struct {
	*actionSession
	guild string
}

func (s *partialReader) ChannelMessage(channel, id string, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	return &discordgo.Message{ID: id, ChannelID: channel, Author: &discordgo.User{ID: "4"}}, nil
}
func (s *partialReader) Channel(channel string, _ ...discordgo.RequestOption) (*discordgo.Channel, error) {
	return &discordgo.Channel{ID: channel, GuildID: s.guild}, nil
}
func TestPartialRESTValidatesGuild(t *testing.T) {
	for _, g := range []string{"2", "9"} {
		m := coverageManager(t)
		s := &partialReader{&actionSession{}, g}
		m.AnalyzeMessageEdit(s, &discordgo.MessageUpdate{Message: &discordgo.Message{ID: "1", ChannelID: "3", GuildID: "2", Content: "comparte tu contraseña"}})
		c, err := m.GetCase("2", "1")
		if (g == "2") != (err == nil && c.ReviewOnly) {
			t.Error(g, c, err)
		}
	}
}
