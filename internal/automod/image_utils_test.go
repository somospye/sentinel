package automod

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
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
	if err := png.Encode(&encoded, image.NewGray(image.Rect(0, 0, 4000, 3001))); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeBoundedImage(encoded.Bytes()); err == nil {
		t.Fatal("accepted excess pixels")
	}
}

func TestEvidenceIsCroppedAndPixelated(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 300, 200))
	evidence := cropEvidence(img, 8, 60)
	decoded, err := jpeg.Decode(bytes.NewReader(evidence))
	if err != nil {
		t.Fatal(err)
	}
	if b := decoded.Bounds(); b.Dx() != 130 || b.Dy() != 130 {
		t.Fatalf("expected a 65%% center crop, got %dx%d", b.Dx(), b.Dy())
	}

	stripes := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			stripes.Set(x, y, color.White)
		}
	}
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			stripes.Set(x, y, color.Black)
		}
	}
	pixelated := pixelate(stripes, 8)
	black, white := color.RGBA{0, 0, 0, 255}, color.RGBA{255, 255, 255, 255}
	if pixelated.At(0, 0) != black || pixelated.At(7, 7) != black || pixelated.At(8, 0) != white || pixelated.At(8, 8) != white {
		t.Fatalf("pixelation: (0,0)=%v (7,7)=%v (8,0)=%v (8,8)=%v", pixelated.At(0, 0), pixelated.At(7, 7), pixelated.At(8, 0), pixelated.At(8, 8))
	}
}
