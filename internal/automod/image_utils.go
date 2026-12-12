package automod

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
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
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return nil, fmt.Errorf("dimensiones de imagen inválidas o demasiado grandes")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	return img, err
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
