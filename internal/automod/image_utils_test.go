package automod

import (
	"bytes"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDownloadImageBoundaries(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write(encoded.Bytes())
		case "/large":
			_, _ = w.Write(make([]byte, maxImageBytes+1))
		default:
			http.Error(w, "failure", http.StatusBadGateway)
		}
	}))
	defer server.Close()
	if _, err := defaultDownloadImage(server.URL + "/ok"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/large", "/error"} {
		if _, err := defaultDownloadImage(server.URL + path); err == nil {
			t.Fatalf("%s accepted", path)
		}
	}
}

func TestDecodeRejectsExcessPixels(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewGray(image.Rect(0, 0, 4200, 3001))); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeBoundedImage(encoded.Bytes()); err == nil {
		t.Fatal("accepted excess pixels")
	}
}

func decodeEvidence(t *testing.T, data []byte) image.Image {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// sharpness is the largest jump between neighbouring pixels of the middle row.
func sharpness(img image.Image) int {
	b, jump := img.Bounds(), 0
	y := b.Min.Y + b.Dy()/2
	for x := b.Min.X + 1; x < b.Max.X; x++ {
		left, right := color.GrayModel.Convert(img.At(x-1, y)).(color.Gray), color.GrayModel.Convert(img.At(x, y)).(color.Gray)
		jump = max(jump, int(left.Y)-int(right.Y), int(right.Y)-int(left.Y))
	}
	return jump
}

func TestEvidenceKeepsTheWholePicture(t *testing.T) {
	// Vertical stripes of 20 px: the full frame must stay readable.
	img := image.NewRGBA(image.Rect(0, 0, 2000, 1000))
	for y := range 1000 {
		for x := range 2000 {
			if x/20%2 == 0 {
				img.Set(x, y, color.White)
			} else {
				img.Set(x, y, color.Black)
			}
		}
	}
	scam := decodeEvidence(t, evidenceImage(img))
	if b := scam.Bounds(); b.Dx() != 1280 || b.Dy() != 640 {
		t.Fatalf("la evidencia no conserva el encuadre: %v", b)
	}
	if jump := sharpness(scam); jump < 120 {
		t.Errorf("la evidencia de estafa perdió nitidez: %d", jump)
	}
	hidden := decodeEvidence(t, blurredEvidence(img))
	if b := hidden.Bounds(); b.Dx() != 640 || b.Dy() != 320 {
		t.Fatalf("la evidencia difuminada no conserva el encuadre: %v", b)
	}
	if jump := sharpness(hidden); jump > 40 {
		t.Errorf("la evidencia NSFW deja ver el detalle: %d", jump)
	}
	small := image.NewGray(image.Rect(0, 0, 30, 20))
	if b := decodeEvidence(t, evidenceImage(small)).Bounds(); b.Dx() != 30 || b.Dy() != 20 {
		t.Errorf("una imagen pequeña no debe ampliarse: %v", b)
	}
}

func TestImageFailureNamesTheCauseWithoutTheURL(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL + "/firma-secreta"
	_, missing := defaultDownloadImage(url)
	server.Close()
	_, offline := defaultDownloadImage(url)
	_, unknown := decodeBoundedImage([]byte("esto no es una imagen"))
	_, heavy := decodeBoundedImage(make([]byte, maxImageBytes+1))
	for want, err := range map[string]error{
		"Discord respondió 404": missing, "no se pudo descargar": offline, "formato no compatible": unknown, "pesa más de 10 MB": heavy,
	} {
		if got := imageFailure(err); !strings.Contains(got, want) || strings.Contains(got, "firma-secreta") {
			t.Errorf("causa %q: %q", want, got)
		}
	}
}

type copyFixture struct {
	fixtureScanner
	score float32
	err   error
}

func (f copyFixture) CopyScore(string, image.Image) (float32, error) { return f.score, f.err }

func TestCopyScoreDecidesBetweenKickAndReview(t *testing.T) {
	ordinary, known := image.NewGray(image.Rect(0, 0, 9, 9)), image.NewGray(image.Rect(0, 0, 2, 9))
	for _, tc := range []struct {
		name          string
		scanner       ImageScanner
		img           image.Image
		scam, similar bool
		failure       string
	}{
		{"captura normal", copyFixture{score: 0.39}, ordinary, false, false, ""},
		{"copia dudosa", copyFixture{score: 0.5}, ordinary, false, true, ""},
		{"copia recortada", copyFixture{score: 0.75}, ordinary, true, false, ""},
		{"referencia exacta", copyFixture{score: 0}, known, true, false, ""},
		{"fallo del modelo", copyFixture{err: errors.New("onnx")}, ordinary, false, false, "fallo de comparación"},
		{"sin modelo de copias", fixtureScanner{}, ordinary, false, false, ""},
	} {
		r := (&Manager{Scanner: tc.scanner}).infer("2", tc.img, Config{})
		if r.scam != tc.scam || r.similar != tc.similar || r.failure != tc.failure || (len(r.scamEvidence) > 0) != tc.scam || r.complete["scam"] != (tc.failure == "") {
			t.Errorf("%s: %+v", tc.name, r)
		}
	}
}

// 156 bytes whose transparency is smaller than the picture (GO-2026-5061).
// Reading its pixels used to stop the whole bot.
func TestMismatchedWebPDoesNotStopTheBot(t *testing.T) {
	data, err := hex.DecodeString("524946469400000057454250565038580a000000100000003f00003f0000414c504810000000010750c088080009e1ff7b2da2ffa91f565038205e000000b006009d012a800080003eb55aaa50a72523a2a08800e01689696ee174997000013db622f105473db117882a39ed88bc4151cf6c45e20a8e7b622f104d8000fefe1efbff86d5595b7fffcb3ff3fbe2ef7c2168def47c133e100000000000")
	if err != nil {
		t.Fatal(err)
	}
	img, err := decodeBoundedImage(data)
	if err == nil {
		fingerprint(img)
		t.Error("se aceptó una imagen incoherente")
	}
}
