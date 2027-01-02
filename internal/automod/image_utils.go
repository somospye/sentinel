package automod

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"time"

	_ "golang.org/x/image/webp"

	"golang.org/x/image/draw"
)

func resizeImage(img image.Image, width, height int) image.Image {
	return resizeZone(img, img.Bounds(), width, height)
}

func resizeZone(img image.Image, zone image.Rectangle, width, height int) image.Image {
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, zone, draw.Over, nil)
	return dst
}

// fitSize keeps the proportions and never enlarges.
func fitSize(b image.Rectangle, side int) (width, height int) {
	longest := max(b.Dx(), b.Dy())
	if longest <= side {
		return b.Dx(), b.Dy()
	}
	return max(1, b.Dx()*side/longest), max(1, b.Dy()*side/longest)
}

func shrinkImage(img image.Image, side int) image.Image {
	width, height := fitSize(img.Bounds(), side)
	if width == img.Bounds().Dx() && height == img.Bounds().Dy() {
		return img
	}
	return resizeImage(img, width, height)
}

const (
	evidenceSide = 1280 // enough to read the text of a screenshot
	blurSide     = 640
	blurSamples  = 48 // detail left along the longest side of a hidden picture
)

// evidenceImage is the complete picture, so staff can read and judge it.
func evidenceImage(img image.Image) []byte {
	return encodeEvidence(shrinkImage(img, evidenceSide), 88)
}

// blurredEvidence shows the whole frame without detail. The original is never
// uploaded again.
func blurredEvidence(img image.Image) []byte {
	width, height := fitSize(img.Bounds(), blurSide)
	return encodeEvidence(resizeImage(shrinkImage(img, blurSamples), width, height), 85)
}

func encodeEvidence(img image.Image, quality int) []byte {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil
	}
	return buf.Bytes()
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

// Discord accepts 10 MB from any account, and phones take 12.5 megapixel photos:
// a lower limit would leave common pictures unseen.
const maxImageBytes = 10 << 20
const maxImagePixels = 12_600_000

// Causes that staff can understand; anything else may carry the file URL.
var (
	errImageBytes    = errors.New("pesa más de 10 MB")
	errImagePixels   = errors.New("supera los 12 megapíxeles")
	errImageAnimated = errors.New("es una animación")
)

type imageStatusError int

func (e imageStatusError) Error() string { return fmt.Sprintf("Discord respondió %d", int(e)) }

const imageUnseen = "imagen sin analizar: "

func imageFailure(err error) string {
	cause := "no se pudo descargar o está dañada"
	var status imageStatusError
	switch {
	case errors.Is(err, errImageBytes), errors.Is(err, errImagePixels), errors.Is(err, errImageAnimated):
		cause = err.Error()
	case errors.Is(err, image.ErrFormat):
		cause = "formato no compatible"
	case errors.As(err, &status):
		cause = status.Error()
	}
	return imageUnseen + cause
}

var imageHTTPClient = &http.Client{Timeout: 10 * time.Second}

func decodeBoundedImage(data []byte) (out image.Image, failure error) {
	// A decoder that fails on a malicious file must not stop the whole bot.
	defer func() {
		if r := recover(); r != nil {
			out, failure = nil, fmt.Errorf("el decodificador falló: %v", r)
		}
	}()
	if len(data) > maxImageBytes {
		return nil, errImageBytes
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || max(cfg.Width, cfg.Height) > 16384 || int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return nil, errImagePixels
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
	if img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
		return nil, errors.New("el tamaño declarado no es el de la imagen")
	}
	if (format == "gif" && (r.Len() != 1 || data[len(data)-1] != 0x3b)) ||
		(format == "png" && bytes.Contains(data, []byte("acTL"))) ||
		(format == "webp" && bytes.Contains(data, []byte("ANIM"))) {
		return nil, errImageAnimated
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
		return nil, imageStatusError(resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil {
		return nil, err
	}
	return decodeBoundedImage(data)
}
