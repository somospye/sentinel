package automod

import (
	"context"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

type reviewTransport func(*http.Request) (*http.Response, error)

func (f reviewTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDeepSeekCanOnlyFilterScamReviews(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		png.Encode(w, image.NewGray(image.Rect(0, 0, 2, 1)))
	}))
	defer server.Close()
	const clear = `{"choices":[{"finish_reason":"stop","message":{"content":"{\"verdict\":\"clear\"}"}}]}`
	for _, tc := range []struct {
		name         string
		status       int
		body, reason string
	}{
		{"clear", 200, clear, ""},
		{"scam", 200, strings.Replace(clear, "clear", "scam", 1), deepSeekScamReason},
		{"uncertain", 200, strings.Replace(clear, "clear", "uncertain", 1), "no concluyente"},
		{"invalid verdict", 200, strings.Replace(clear, "clear", "other", 1), "no disponible"},
		{"truncated", 200, strings.Replace(clear, "stop", "length", 1), "no disponible"},
		{"oversize", 200, clear + strings.Repeat(" ", 32768), "no disponible"},
		{"rate limited", 429, clear, "no disponible"},
		{"timeout", 0, "", "no disponible"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := coverageManager(t)
			m.GuildConfig["2"] = &Config{DeepSeekScam: true, LogChannelID: "staff"}
			msg := coverageMessage(server.URL + "/private.png")
			msg.Content = "mensaje privado de prueba"
			calls := 0
			client := &http.Client{Transport: reviewTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				defer r.Body.Close()
				data, err := io.ReadAll(r.Body)
				body := string(data)
				if err != nil || r.Method != "POST" || r.URL.String() != "https://api.deepseek.com/chat/completions" || r.Header.Get("Authorization") != "Bearer test-key" || !strings.Contains(body, "data:image/jpeg;base64,") || strings.Contains(body, server.URL) || strings.Contains(body, msg.Content) || strings.Contains(body, "test-key") {
					t.Error("unexpected DeepSeek request")
				}
				if tc.status == 0 {
					return nil, context.DeadlineExceeded
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			m.checkScam = func(img image.Image) (string, error) { return reviewImage(client, "test-key", img) }
			s := &actionSession{}
			m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
			m.imageJobs.stop()
			if calls != 1 || s.deletes+s.kicks+s.timeouts+s.channelLists != 0 {
				t.Fatalf("calls=%d, actions=%+v", calls, s)
			}
			cases, err := m.ListCases("2", "", false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.reason == "" {
				if len(cases) != 0 || s.sends != 0 {
					t.Fatal("clear image caused an alert")
				}
				return
			}
			if len(cases) != 1 || !cases[0].ReviewOnly || cases[0].Status != "pending" || !strings.Contains(cases[0].Reason, tc.reason) || s.noticeChannel != "staff" || len(s.notice.Files) != 0 {
				t.Fatalf("unexpected case or notice: %+v, %+v", cases, s.notice)
			}
		})
	}
}

func TestDeepSeekClearDoesNotExcuseAnotherAttachment(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		img := image.NewGray(image.Rect(0, 0, 2, 1))
		if r.URL.Path == "/second" {
			img.Pix[0] = 255
		}
		png.Encode(w, img)
	}))
	defer server.Close()
	m := coverageManager(t)
	m.GuildConfig["2"].DeepSeekScam = true
	calls := 0
	m.checkScam = func(image.Image) (string, error) { calls++; return "clear", nil }
	msg := coverageMessage(server.URL)
	msg.Attachments = append(msg.Attachments, coverageMessage(server.URL + "/second").Attachments[0])
	s := &actionSession{}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
	m.imageJobs.stop()
	c, err := m.GetCase(msg.GuildID, msg.ID)
	if calls != 1 || err != nil || !c.ReviewOnly || c.Reason != ScamImageReason || s.kicks+s.deletes+s.timeouts != 0 {
		t.Fatalf("want one call and local review for second match; calls=%d case=%+v err=%v", calls, c, err)
	}
}

func TestDeepSeekRequiresCurrentConsentAndLocalMatch(t *testing.T) {
	m := coverageManager(t)
	calls := 0
	m.checkScam = func(image.Image) (string, error) { calls++; return "clear", nil }
	img := image.NewGray(image.Rect(0, 0, 2, 1))
	cfg := Config{DeepSeekScam: true}
	m.scanImage("3", img, cfg) // queued before consent was revoked
	m.GuildConfig["2"] = &cfg
	m.scanImage("2", img, Config{}) // queued before opt-in
	m.scanImage("2", image.NewGray(image.Rect(0, 0, 1, 1)), cfg)
	m.NSFW = scoreClassifier{score: 0.6, hit: true}
	m.scanImage("2", img, Config{DeepSeekScam: true, NSFWDetection: true})
	if calls != 0 {
		t.Fatalf("sent %d images without an eligible match", calls)
	}
	for range 2 {
		if r := m.scanImage("2", img, cfg); r.scamReason != "" {
			t.Fatal(r.scamReason)
		}
	}
	if calls != 1 {
		t.Fatalf("want one call then cache hit; got %d", calls)
	}
}
