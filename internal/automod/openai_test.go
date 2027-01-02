package automod

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeOpenAI struct {
	mu       sync.Mutex
	status   int
	body     string
	requests []string
	keys     []string
	failing  map[string]int // status of each key that does not work
}

const (
	openAIDoubt  = `{"results":[{"flagged":false,"categories":{"sexual":false},"category_scores":{"sexual":0.35}}]}`
	openAIClean  = `{"results":[{"flagged":true,"categories":{"sexual":false,"violence":true},"category_scores":{"sexual":0.01,"violence":0.9}}]}`
	openAISexy   = `{"results":[{"flagged":true,"categories":{"sexual":true},"category_scores":{"sexual":0.41}}]}`
	openAIMargin = `{"results":[{"flagged":false,"categories":{"sexual":false},"category_scores":{"sexual":0.55}}]}`
)

// useOpenAI connects the fixture to a local server, never to the real one.
func (f *spreadFixture) useOpenAI(status int, body string) *fakeOpenAI {
	fake := &fakeOpenAI{status: status, body: body}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sent json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			f.t.Errorf("petición incorrecta: %v", err)
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		fake.requests, fake.keys = append(fake.requests, string(sent)), append(fake.keys, key)
		if status := fake.failing[key]; status != 0 {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(fake.status)
		fmt.Fprint(w, fake.body)
	}))
	f.t.Cleanup(server.Close)
	f.m.openAI = newOpenAI(" primera\n", "segunda")
	f.m.openAI.url = server.URL
	f.m.GuildConfig["2"].OpenAIDetection = true
	return fake
}

// nsfw turns both detectors on, with a fixed answer of the local one.
func (f *spreadFixture) nsfw(score float32) {
	f.m.NSFW = scoreClassifier{score >= 0.5, score}
	f.m.GuildConfig["2"].NSFWDetection = true
}

func TestOpenAIDecidesAndLocalModelIsTheReserve(t *testing.T) {
	for _, tc := range []struct {
		name          string
		local         float32
		status        int
		body          string
		removed, asks int
		reason        string
	}{
		{"OpenAI corrige al local", 0.9, 200, openAIClean, 0, 3, ""},
		{"OpenAI lo marca", 0.1, 200, openAISexy, 1, 3, "Contenido NSFW"},
		{"margen", 0.1, 200, openAIMargin, 1, 3, "Contenido NSFW"},
		{"duda", 0.1, 200, openAIDoubt, 0, 3, "SEXUAL · revisión visual"},
		{"caída, local seguro", 0.9, 503, "", 1, 2, "Contenido NSFW"},
		{"caída, local duda", 0.5, 503, "", 0, 2, "SEXUAL · revisión visual"},
		{"caída, local limpio", 0.1, 503, "", 0, 2, ""},
		{"límite", 0.9, 429, "", 1, 2, "Contenido NSFW"},
		{"respuesta rota", 0.9, 200, "{}", 1, 2, "Contenido NSFW"},
	} {
		f := newSpreadFixture(t)
		fake := f.useOpenAI(tc.status, tc.body)
		f.nsfw(tc.local)
		f.post("1", "11", "", f.pictures(5, 3))
		f.wait()
		if len(f.s.removed) != tc.removed || len(fake.requests) != tc.asks || len(f.s.timeouts) != 0 || f.s.kicks != 0 {
			t.Errorf("%s: borrados=%d consultas=%d aislamientos=%d", tc.name, len(f.s.removed), len(fake.requests), len(f.s.timeouts))
		}
		c, err := f.m.cases.Get("2", "1")
		if c.Reason != tc.reason || (err == nil) != (tc.reason != "") {
			t.Errorf("%s: motivo %q, se esperaba %q", tc.name, c.Reason, tc.reason)
		}
		if tc.removed == 1 && (len(f.s.notices) != 1 || len(f.s.notices[0].Files) != 1 || !strings.Contains(noticeText(f.s.notices[0]), "Mensaje eliminado")) {
			t.Errorf("%s: falta el registro con la imagen difuminada", tc.name)
		}
		if len(fake.requests) > 0 && !strings.Contains(fake.requests[0], "data:image/jpeg;base64,") {
			t.Error("no se envió la imagen reducida")
		}
	}
}

func TestOpenAIWorksWithoutTheLocalModel(t *testing.T) {
	f := newSpreadFixture(t)
	f.useOpenAI(200, openAISexy)
	f.m.GuildConfig["2"].NSFWDetection = true
	f.m.NSFW = nil
	if !f.m.NSFWReady("2") {
		t.Error("el panel diría que no hay detector")
	}
	f.post("1", "11", "", f.pictures(5, 1))
	f.wait()
	if len(f.s.removed) != 1 {
		t.Fatal("OpenAI no decidió sin el modelo local")
	}
}

func TestLocalModelOnlyWhenBothKeysFail(t *testing.T) {
	for _, status := range []int{401, 403, 429, 500, 503} {
		f := newSpreadFixture(t)
		fake := f.useOpenAI(200, openAIClean)
		f.nsfw(0.9) // the local model would remove it
		fake.failing = map[string]int{"primera": status}
		img := image.NewGray(image.Rect(0, 0, 9, 9))
		for range 2 {
			if v, err := f.m.judgeNSFW("2", img, true); err != nil || v.source != openAIName || v.remove {
				t.Errorf("%d: con una clave viva decidió %q", status, v.source)
			}
		}
		if got := strings.Join(fake.keys, " "); got != "primera segunda segunda" {
			t.Errorf("%d: claves usadas: %s", status, got)
		}
		fake.failing["segunda"] = status
		if v, err := f.m.judgeNSFW("2", img, true); err != nil || v.source == openAIName || !v.remove {
			t.Errorf("%d: sin claves vivas decidió %q", status, v.source)
		}
		if !f.m.openAI.pausedAt(time.Now()) {
			t.Errorf("%d: no quedó en pausa sin claves", status)
		}
	}
}

func TestBadPictureDoesNotPauseTheKeys(t *testing.T) {
	f := newSpreadFixture(t)
	fake := f.useOpenAI(400, "")
	if _, _, err := f.m.openAI.sexual(image.NewGray(image.Rect(0, 0, 9, 9))); err == nil || len(fake.keys) != 1 || f.m.openAI.pausedAt(time.Now()) {
		t.Errorf("err=%v consultas=%d", err, len(fake.keys))
	}
}

func TestLocalVerdictIsNotKeptAfterTheOutage(t *testing.T) {
	f := newSpreadFixture(t)
	fake := f.useOpenAI(503, "")
	f.nsfw(0.9)
	img, cfg := image.NewGray(image.Rect(0, 0, 9, 9)), *f.m.GuildConfig["2"]
	if !f.m.scanImage("2", img, cfg).sexual {
		t.Fatal("el modelo local no cubrió la caída")
	}
	fake.mu.Lock()
	fake.status, fake.body = 200, openAIClean
	fake.mu.Unlock()
	f.m.openAI.mu.Lock()
	clear(f.m.openAI.paused)
	f.m.openAI.mu.Unlock()
	if f.m.scanImage("2", img, cfg).sexual {
		t.Error("se reutilizó la respuesta local cuando OpenAI ya había vuelto")
	}
	asked := len(fake.requests)
	f.m.scanImage("2", img, cfg)
	if len(fake.requests) != asked {
		t.Error("se consultó dos veces la misma imagen")
	}
}

func TestNSFWFromTheTerminal(t *testing.T) {
	f := newSpreadFixture(t)
	fake := f.useOpenAI(200, openAISexy)
	f.nsfw(0.5)
	path := filepath.Join(t.TempDir(), "foto.png")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(png.Encode(file, image.NewGray(image.Rect(0, 0, 9, 9))), file.Close()); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if !f.m.tryNSFW(&out, []string{filepath.Dir(path)}, false) || !strings.Contains(out.String(), "foto.png") || !strings.Contains(out.String(), "OpenAI") || !strings.Contains(out.String(), "BORRA") {
		t.Errorf("salida: %s", out.String())
	}
	out.Reset()
	asked := len(fake.requests)
	if !f.m.tryNSFW(&out, []string{path}, true) || !strings.Contains(out.String(), "local") || !strings.Contains(out.String(), "ABRE UN CASO") || len(fake.requests) != asked {
		t.Errorf("salida con --local: %s", out.String())
	}
	out.Reset()
	if f.m.tryNSFW(&out, []string{path + ".no"}, true) {
		t.Error("un archivo que no existe se dio por bueno")
	}
}

func TestOpenAIIsOnlyForNSFW(t *testing.T) {
	f := newSpreadFixture(t)
	fake := f.useOpenAI(200, openAISexy)
	f.post("1", "11", "te voy a matar", nil)
	f.post("2", "11", "", f.pictures(5, 1)) // nsfw-detection is off
	f.wait()
	f.nsfw(0.5)
	f.m.GuildConfig["2"].OpenAIDetection = false
	f.post("3", "11", "", f.pictures(9, 1))
	f.wait()
	if len(fake.requests) != 0 {
		t.Fatalf("consultas: %d", len(fake.requests))
	}
	f.unpunished()
}

func TestOpenAIDoesNotDelayASanction(t *testing.T) {
	f := newSpreadFixture(t)
	fake := f.useOpenAI(200, openAISexy)
	f.nsfw(0.5)
	f.post("1", "11", "", f.pictures(2, 2)) // width 2 is a known scam
	f.wait()
	if f.s.kicks != 1 || len(fake.requests) != 0 {
		t.Fatalf("expulsiones=%d consultas=%d", f.s.kicks, len(fake.requests))
	}
}

func TestOpenAIPausesAfterALimit(t *testing.T) {
	f := newSpreadFixture(t)
	fake := f.useOpenAI(429, `{"error":{"message":"Too Many Requests"}}`)
	f.nsfw(0.5)
	f.post("1", "11", "", f.pictures(5, 3))
	f.wait()
	if len(fake.requests) != 2 {
		t.Fatalf("consultas durante la pausa: %d", len(fake.requests))
	}
	now := time.Now()
	if !f.m.openAI.pausedAt(now.Add(110*time.Second)) || f.m.openAI.pausedAt(now.Add(130*time.Second)) {
		t.Error("no se respetó Retry-After")
	}
	if status := f.m.ModerationStatus("2"); !strings.Contains(status, "OpenAI: en pausa · 0/3") {
		t.Error(status)
	}
	f.unpunished()
}

func TestOpenAIRejectsIncompleteAnswers(t *testing.T) {
	for _, body := range []string{"", "{}", `{"results":[]}`, `{"results":[{}]}`, "<html>"} {
		f := newSpreadFixture(t)
		f.useOpenAI(200, body)
		if _, _, err := f.m.openAI.sexual(image.NewGray(image.Rect(0, 0, 9, 9))); err == nil {
			t.Errorf("%q se aceptó", body)
		}
	}
	if newOpenAI(" \n") != nil {
		t.Error("una clave vacía activó OpenAI")
	}
}
