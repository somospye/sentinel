//go:build native

package automod

import (
	"image"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	ort "github.com/yalue/onnxruntime_go"
)

func TestNativeOCR(t *testing.T) {
	path, err := exec.LookPath("tesseract")
	if err != nil {
		t.Skip("install tesseract with spa and eng")
	}
	img := image.NewRGBA(image.Rect(0, 0, 180, 40))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	d := font.Drawer{Dst: img, Src: image.Black, Face: basicfont.Face7x13, Dot: fixed.P(12, 24)}
	d.DrawString("TEST MESSAGE 12345")
	text, err := runOCR(path, resizeImage(img, 900, 200))
	if err != nil || !strings.Contains(text, "MESSAGE") {
		t.Fatalf("OCR: %q, %v", text, err)
	}
	t.Logf("OCR: %q", text)
}

func TestNativeSafetyModels(t *testing.T) {
	t.Chdir("../..")
	if _, err := os.Stat("models/clip_safety.json"); os.IsNotExist(err) {
		t.Skip("prepare optional models with scripts/prepare-moderation.py")
	}
	ort.SetSharedLibraryPath(GetSharedLibPath())
	if err := ort.InitializeEnvironment(); err != nil {
		t.Fatal(err)
	}
	defer ort.DestroyEnvironment()
	m := NewManager(filepath.Join(t.TempDir(), "config.json"))
	defer m.CloseImages()
	r := m.infer("100", image.NewGray(image.Rect(0, 0, 320, 240)), Config{NSFWDetection: true, GoreDetection: true, ViolenceDetection: true, SensitiveDetection: true})
	if r.failure != "" || len(r.complete) != 5 {
		t.Fatalf("inference: %+v", r)
	}
	t.Logf("completed: %v", r.complete)
}

// Only the native smoke test needs the deployment layout and real model.
func TestNativeScamInference(t *testing.T) {
	t.Chdir("../..")
	ort.SetSharedLibraryPath(GetSharedLibPath())
	if err := ort.InitializeEnvironment(); err != nil {
		t.Fatal(err)
	}
	defer ort.DestroyEnvironment()
	session, err := SessionWrapper()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	v, err := session.Run(image.NewRGBA(image.Rect(0, 0, 224, 224)))
	if err != nil || len(v) != 1000 {
		t.Fatalf("inferencia: %d valores, error %v", len(v), err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/valid" {
			http.NotFound(w, r)
			return
		}
		_ = png.Encode(w, img)
	}))
	defer server.Close()
	scanner := &CLIPScanner{session: session, guildImages: make(map[string][]ScamImage), guildErrors: make(map[string]error)}
	m := &Manager{Scanner: scanner, configPath: filepath.Join(t.TempDir(), "config.json")}
	var wg sync.WaitGroup
	names := [2]string{}
	for i := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name, err := m.AddScamReference("1", server.URL+"/valid")
			if err != nil {
				t.Error(err)
			}
			names[i] = name
		}()
	}
	wg.Wait()
	if names[0] == names[1] {
		t.Fatal("altas simultáneas con el mismo nombre")
	}
	if _, err := m.AddScamReference("1", server.URL+"/invalid"); err == nil {
		t.Fatal("alta inválida aceptada")
	}
	scanner.guildImages = make(map[string][]ScamImage)
	m.LoadGuildReferences()
	for _, guild := range []string{"1", "2"} {
		hit, err := scanner.CompareGuild(guild, img)
		if err != nil || hit != (guild == "1") {
			t.Fatalf("referencia tras reinicio, servidor %s: %t, %v", guild, hit, err)
		}
	}
}
