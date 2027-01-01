package automod

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"log"
	"os/exec"
	"strings"
	"time"
)

func (m *Manager) loadDetectors() {
	probe := image.NewRGBA(image.Rect(0, 0, 224, 224))
	if m.Scanner != nil {
		if _, err := m.Scanner.CompareGuild("", probe); err != nil {
			log.Printf("Comparador no operativo: %v", err)
			m.Scanner.Close()
			m.Scanner = nil
		}
	}
	if m.NSFW != nil {
		if _, score, err := m.NSFW.Classify(probe); err != nil || !(score >= 0 && score <= 1) {
			log.Printf("Respuesta NSFW inválida: %v", err)
			m.NSFW.Close()
			m.NSFW = nil
		}
	}
	detector, err := newGraphicDetector()
	if err == nil {
		if _, err = detector.classify(probe); err == nil {
			m.graphic = detector
		} else {
			detector.Close()
		}
	}
	if err != nil {
		log.Printf("Clasificación gráfica no disponible: %v", err)
	}
	if path, err := exec.LookPath("tesseract"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		langs, err := exec.CommandContext(ctx, path, "--list-langs").Output()
		available := map[string]bool{}
		for _, lang := range strings.Fields(string(langs)) {
			available[lang] = true
		}
		if err == nil && available["spa"] && available["eng"] {
			m.ocr = func(img image.Image) (string, error) { return runOCR(path, img) }
		}
	}
	if m.ocr == nil {
		log.Print("OCR no disponible: se requiere tesseract con spa y eng")
	}
	if model, err := newSemanticModel(); err != nil {
		log.Printf("Clasificación semántica no disponible: %v", err)
	} else {
		m.semantic = model
	}
	m.loadReputation()
	m.loadScamLinks()
}

// Re-encode decoded pixels. No filenames, URLs or user options go to the process.
func runOCR(path string, img image.Image) (string, error) {
	b := img.Bounds()
	if side := max(b.Dx(), b.Dy()); side > 1800 {
		img = resizeImage(img, max(1, 1800*b.Dx()/side), max(1, 1800*b.Dy()/side))
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "stdin", "stdout", "-l", "spa+eng", "--psm", "11")
	cmd.Stdin = &buf
	data, err := cmd.Output()
	if err != nil {
		return "", err
	}
	if len(data) > 8192 {
		return "", fmt.Errorf("OCR demasiado extenso")
	}
	return string(data), nil
}
