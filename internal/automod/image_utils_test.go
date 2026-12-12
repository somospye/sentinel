package automod

import (
	"bytes"
	"image"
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
