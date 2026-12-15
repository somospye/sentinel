package automod

import (
	"bytes"
	"fmt"
	"image"
	"image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"time"

	_ "golang.org/x/image/webp"

	"golang.org/x/image/draw"
)

func resizeImage(img image.Image, width, height int) image.Image {
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Over, nil)
	return dst
}

func loadImage(path string) (image.Image, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("No se pudo abrir %s: %w", path, err)
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxImageBytes+1))
	if err != nil {
		return nil, err
	}
	img, err := decodeBoundedImage(data)
	if err != nil {
		return nil, fmt.Errorf("No se pudo decodificar %s: %w", path, err)
	}

	return img, nil
}

var DownloadImage = defaultDownloadImage

const maxImageBytes = 8 << 20
const maxImagePixels = 12_000_000

var imageHTTPClient = &http.Client{Timeout: 10 * time.Second}

func decodeBoundedImage(data []byte) (image.Image, error) {
	if len(data) > maxImageBytes {
		return nil, fmt.Errorf("imagen demasiado grande")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || max(cfg.Width, cfg.Height) > 16384 || int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return nil, fmt.Errorf("dimensiones de imagen inválidas o demasiado grandes")
	}
	// Do not allocate an unbounded sequence of frames or certify the first
	// frame as the whole attachment. GIF Decode stops at the first frame.
	r := bytes.NewReader(data)
	var img image.Image
	if format == "gif" {
		img, err = gif.Decode(r) // image.Decode would buffer beyond the frame.
	} else {
		img, _, err = image.Decode(r)
	}
	if err != nil {
		return nil, err
	}
	if (format == "gif" && (r.Len() != 1 || data[len(data)-1] != 0x3b)) ||
		(format == "png" && bytes.Contains(data, []byte("acTL"))) ||
		(format == "webp" && bytes.Contains(data, []byte("ANIM"))) {
		return nil, fmt.Errorf("animación requiere revisión")
	}
	return img, nil
}

func defaultDownloadImage(url string) (image.Image, error) {
	resp, err := imageHTTPClient.Get(url)

	if err != nil {
		return nil, err
	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Falla descargando imagen: %s", resp.Status)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil {
		return nil, err
	}
	return decodeBoundedImage(data)
}
