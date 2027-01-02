package automod

import (
	"errors"
	"fmt"
	"image"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"
)

// Scores from which a picture is removed or left to staff.
const (
	localRemove  = 0.7
	localReview  = 0.35
	openAIRemove = 0.5
	openAIReview = 0.3
)

type nsfwVerdict struct {
	source         string
	score          float64
	remove, review bool
	reserve        bool // OpenAI should have decided, but it did not answer
}

// judgeNSFW asks OpenAI and uses the local model only when it does not answer.
func (m *Manager) judgeNSFW(guild string, img image.Image, remote bool) (nsfwVerdict, error) {
	remote = remote && m.openAI != nil
	if remote {
		hit, score, err := m.openAI.sexual(img)
		m.monitor.update(guild, func(c *coverage) {
			x := c.categories[openAIName]
			x.requested++
			if err == nil {
				x.completed++
			}
			c.categories[openAIName] = x
		})
		if err == nil {
			hit = hit || score >= openAIRemove
			return nsfwVerdict{source: openAIName, score: score, remove: hit, review: !hit && score >= openAIReview}, nil
		}
		if !errors.Is(err, errOpenAIPaused) {
			log.Printf("Consulta a OpenAI fallida; decide el modelo local: %v", err)
		}
	}
	if m.NSFW == nil {
		return nsfwVerdict{}, errors.New("modelo NSFW no disponible")
	}
	hit, score, err := m.NSFW.Classify(img)
	if err != nil || !(score >= 0 && score <= 1) {
		return nsfwVerdict{}, errors.New("fallo NSFW")
	}
	hit = hit && score >= localRemove
	return nsfwVerdict{source: "modelo local", score: float64(score), remove: hit, review: !hit && score >= localReview, reserve: remote}, nil
}

// NSFWReady tells whether something can look for NSFW in this server.
func (m *Manager) NSFWReady(guild string) bool {
	return m.NSFW != nil || (m.openAI != nil && m.ConfigFor(guild).OpenAIDetection)
}

// TryNSFW shows in a terminal what the bot would do with some pictures. It
// does not connect to Discord. "--local" skips OpenAI, as during an outage.
func TryNSFW(out io.Writer, args []string) bool {
	m := &Manager{openAI: newOpenAI(os.Getenv("OPENAI_API_KEY"), os.Getenv("OPENAI_API_KEY_2"))}
	if detector, err := NewNSFWDetector(); err != nil {
		fmt.Fprintf(out, "Modelo local no disponible: %v\n", err)
	} else {
		m.NSFW = detector
		defer detector.Close()
	}
	local := false
	var paths []string
	for _, arg := range args {
		if arg == "--local" {
			local = true
		} else {
			paths = append(paths, arg)
		}
	}
	if len(paths) == 0 {
		fmt.Fprintln(out, "Uso: sentinel nsfw [--local] imagen-o-carpeta...")
		return false
	}
	if m.openAI == nil && !local {
		fmt.Fprintln(out, "Sin OPENAI_API_KEY: solo decide el modelo local.")
	}
	return m.tryNSFW(out, paths, local)
}

func (m *Manager) tryNSFW(out io.Writer, paths []string, local bool) bool {
	ok := true
	for _, path := range paths {
		files := []string{path}
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			files, _ = filepath.Glob(filepath.Join(path, "*.*"))
		}
		for _, file := range files {
			name := filepath.Base(file)
			img, err := loadImage(file)
			if err != nil {
				fmt.Fprintf(out, "%-28.28s  no se pudo abrir: %v\n", name, errors.Unwrap(err))
				ok = false
				continue
			}
			start := time.Now()
			v, err := m.judgeNSFW("", img, !local)
			if err != nil {
				fmt.Fprintf(out, "%-28.28s  %v\n", name, err)
				ok = false
				continue
			}
			action := "no hace nada"
			if v.remove {
				action = "BORRA y avisa"
			} else if v.review {
				action = "ABRE UN CASO"
			}
			fmt.Fprintf(out, "%-28.28s  %-13s  %-12s %5.1f %%  %d ms\n", name, action, v.source, 100*v.score, time.Since(start).Milliseconds())
		}
	}
	return ok
}
