//go:build native

package automod

import (
	"encoding/json"
	"image"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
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

func TestNativeSemanticTextAndOCR(t *testing.T) {
	t.Chdir("../..")
	if _, err := os.Stat("models/semantic.onnx"); os.IsNotExist(err) {
		t.Skip("prepare MiniLM with scripts/prepare-moderation.py")
	}
	ort.SetSharedLibraryPath(GetSharedLibPath())
	if err := ort.InitializeEnvironment(); err != nil {
		t.Fatal(err)
	}
	defer ort.DestroyEnvironment()
	m := coverageManager(t)
	defer func() { m.Scanner = nil; m.CloseImages() }()
	m.loadDetectors()
	cfg := m.GuildConfig["2"]
	if err := json.Unmarshal([]byte(`{"semantic_detection":true,"ocr_detection":true}`), cfg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.ModerationStatus("2"), "semántica: listo") {
		t.Fatal(m.ModerationStatus("2"))
	}
	// Reference IDs from the pinned Hugging Face tokenizer (excluding BOS/EOS).
	if ids := m.semantic.Vocab.encode("Para recibir el dinero que ganaste primero tienes que abonar una comisión."); !slices.Equal(ids, []int64{1720, 54299, 88, 47221, 41, 79304, 67, 72218, 38138, 41, 45664, 147, 220, 135381, 5}) {
		t.Fatalf("tokenizer mismatch: %v", ids)
	}
	t.Run("rendered", func(t *testing.T) {
		if m.ocr == nil {
			t.Skip("install tesseract with spa and eng")
		}
		img := image.NewRGBA(image.Rect(0, 0, 510, 40))
		draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
		d := font.Drawer{Dst: img, Src: image.Black, Face: basicfont.Face7x13, Dot: fixed.P(12, 24)}
		d.DrawString("Pay a processing charge before we can release your lottery winnings.")
		r := m.infer("2", resizeImage(img, 1530, 120), *cfg)
		if r.failure != "" || r.ocrRisk < reviewThreshold {
			t.Fatalf("OCR to MiniLM: %+v", r)
		}
	})
	for i, tc := range []struct {
		text   string
		review bool
	}{
		{"Para recibir el dinero que ganaste primero tienes que abonar una comisión.", true},
		{"Pay a processing charge before we can release your lottery winnings.", true},
		{"Jamás pagues por adelantado para cobrar un supuesto premio, es una estafa.", false},
		{"Never share your password with anyone.", false},
		{"¿Alguien sabe cómo compilar este proyecto en Windows?", false},
	} {
		if m.contentRisk(tc.text) >= reviewThreshold {
			t.Fatal("fixture already detected by rules")
		}
		msg := coverageMessage("")
		msg.ID = string(rune('1' + i))
		msg.Content, msg.Attachments = tc.text, nil
		s := &actionSession{}
		m.AnalyzeMessageEdit(s, &discordgo.MessageUpdate{Message: msg})
		c, err := m.GetCase(msg.GuildID, msg.ID)
		if (err == nil) != tc.review || (tc.review && (!c.ReviewOnly || !strings.Contains(c.Reason, "semántic"))) || s.kicks != 0 {
			t.Errorf("%d: case=%+v err=%v", i, c, err)
		}
		m.ocr = func(image.Image) (string, error) { return tc.text, nil }
		r := m.infer("2", image.NewGray(image.Rect(0, 0, 5, 5)), *cfg)
		if r.failure != "" || (r.ocrRisk >= reviewThreshold) != tc.review {
			t.Errorf("%d OCR: %+v", i, r)
		}
		t.Logf("case %d: review text=%t OCR=%t", i, err == nil, r.ocrRisk >= reviewThreshold)
	}
}

func TestNativeSafetyModels(t *testing.T) {
	t.Chdir("../..")
	if _, err := os.Stat(nsfwModelPath); os.IsNotExist(err) {
		t.Skip("prepare optional models with scripts/prepare-moderation.py")
	}
	ort.SetSharedLibraryPath(GetSharedLibPath())
	if err := ort.InitializeEnvironment(); err != nil {
		t.Fatal(err)
	}
	defer ort.DestroyEnvironment()
	m := NewManager(filepath.Join(t.TempDir(), "config.json"))
	defer m.CloseImages()
	r := m.infer("100", image.NewGray(image.Rect(0, 0, 320, 240)), Config{NSFWDetection: true})
	if r.failure != "" || !r.complete["scam"] || !r.complete["sexual"] {
		t.Fatalf("inference: %+v", r)
	}
	t.Logf("completed: %v", r.complete)
}

// Run only with an external, labelled corpus. Never print filenames or image data.
func TestNativeVisualCorpus(t *testing.T) {
	root := os.Getenv("SENTINEL_VISUAL_CORPUS")
	if root == "" {
		t.Skip("set SENTINEL_VISUAL_CORPUS to an absolute path")
	}
	if !filepath.IsAbs(root) {
		t.Fatal("corpus path must be absolute")
	}
	t.Chdir("../..")
	ort.SetSharedLibraryPath(GetSharedLibPath())
	if err := ort.InitializeEnvironment(); err != nil {
		t.Fatal(err)
	}
	defer ort.DestroyEnvironment()
	m := NewManager(filepath.Join(t.TempDir(), "config.json"))
	defer m.CloseImages()
	if m.NSFW == nil || m.Scanner == nil {
		t.Fatal("visual evaluation requires both local models")
	}
	cfg := Config{NSFWDetection: true}
	m.GuildConfig["2"] = &cfg
	original := DownloadImage
	defer func() { DownloadImage = original }()
	DownloadImage = loadImage
	id := 0
	for _, label := range []string{"sexual", "neutral", "drawings", "sexy", "sport", "nudes", "fitness"} {
		dir := filepath.Join(root, label)
		files, err := os.ReadDir(dir)
		if os.IsNotExist(err) && label != "sexual" && label != "neutral" {
			continue
		}
		if err != nil || len(files) == 0 {
			t.Fatalf("missing or empty %s directory", label)
		}
		reviews := 0
		for i, f := range files {
			id++
			msg := coverageMessage(filepath.Join(dir, f.Name()))
			msg.ID, msg.Author.ID = strconv.Itoa(id), strconv.Itoa(id)
			msg.Member = &discordgo.Member{JoinedAt: time.Now().Add(-time.Hour)}
			s := &actionSession{}
			m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
			m.imageJobs.active.Wait()
			if s.deletes+s.timeouts+s.kicks != 0 {
				t.Errorf("%s #%d: unexpected sanction", label, i+1)
			}
			cases, err := m.ListCases("2", msg.Author.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(cases) == 0 {
				continue
			}
			c := cases[0]
			if len(cases) != 1 || !c.ReviewOnly || c.Status != "pending" || !strings.HasPrefix(c.Reason, "Posible contenido NSFW") {
				t.Errorf("%s #%d: not an NSFW review", label, i+1)
				continue
			}
			reviews++
		}
		t.Logf("%s: %d/%d NSFW reviews", label, reviews, len(files))
		if label == "sexual" && 100*reviews < 90*len(files) {
			t.Error("less than 90% of explicit samples reached review")
		}
		if label == "neutral" && 100*reviews > len(files) {
			t.Error("more than 1% of neutral samples reached review")
		}
		if label == "sexy" && 100*reviews > 5*len(files) {
			t.Error("more than 5% of suggestive samples reached review")
		}
	}
	m.monitor.update("2", func(c *coverage) {
		if c.Images != id || c.categories["sexual"].completed != id || c.Pending != 0 || c.Errors != 0 {
			t.Errorf("incomplete evaluation: %+v", c)
		}
	})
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
