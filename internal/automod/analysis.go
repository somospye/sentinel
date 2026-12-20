package automod

import (
	"crypto/sha256"
	"encoding/binary"
	"image"
	"image/draw"
	"os"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
)

// Two inference slots shared with /add-scam. Register waiters before shutdown
// can begin, so CloseImages never frees a model while a job is queued.
func (j *imageJobs) submit(work func()) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed || j.waiting >= 16 {
		return false
	}
	if j.slots == nil {
		j.slots = make(chan struct{}, 2)
	}
	j.waiting++
	j.active.Add(1)
	go func() {
		j.slots <- struct{}{}
		defer j.done()
		j.mu.Lock()
		j.waiting--
		j.mu.Unlock()
		work()
	}()
	return true
}

// The model reports a positive at 0.5, but automatic censorship starts at 0.7.
// Lower positive scores remain review candidates instead of direct action.
const nsfwCensorThreshold = 0.7

type scan struct {
	sexual, ambiguous bool
	scamMatch         bool // Local match, even if the second opinion clears it.
	scamReason        string
	sexualEvidence    []byte
	graphic           string
	ocrRisk           int
	failure           string
	complete          map[string]bool
}

type cacheKey struct {
	guild      string
	pixels     [32]byte
	policy     Config
	generation uint64
}
type imageCache struct {
	mu         sync.Mutex
	generation uint64
	items      map[cacheKey]scan
}

func (c *imageCache) invalidate() { c.mu.Lock(); defer c.mu.Unlock(); c.generation++; c.items = nil }
func fingerprint(img image.Image) [32]byte {
	h := sha256.New()
	b := img.Bounds()
	_ = binary.Write(h, binary.LittleEndian, [2]int64{int64(b.Dx()), int64(b.Dy())})
	row := image.NewRGBA(image.Rect(0, 0, b.Dx(), 1))
	for y := b.Min.Y; y < b.Max.Y; y++ {
		draw.Draw(row, row.Bounds(), img, image.Pt(b.Min.X, y), draw.Src)
		h.Write(row.Pix)
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}
func (m *Manager) scanImage(guild string, img image.Image, cfg Config) scan {
	key := cacheKey{guild: guild, pixels: fingerprint(img), policy: cfg}
	c := &m.cache
	c.mu.Lock()
	key.generation = c.generation
	result, ok := c.items[key]
	c.mu.Unlock()
	if ok {
		return result
	}
	result = m.infer(guild, img, cfg)
	if result.failure != "" {
		// Retry only local inference, never a paid request.
		result = m.infer(guild, img, cfg)
	}
	// Keep incomplete or potentially sensitive images local. Consent may
	// have been revoked while the download was queued.
	if cfg.DeepSeekScam && result.scamMatch && result.failure == "" &&
		!result.sexual && !result.ambiguous && result.graphic == "" && m.ConfigFor(guild).DeepSeekScam {
		m.refineScam(&result, img)
	}
	if result.failure == "" {
		c.mu.Lock()
		if c.items == nil || len(c.items) >= 512 {
			c.items = make(map[cacheKey]scan)
		}
		c.items[key] = result
		c.mu.Unlock()
	}
	return result
}
func requested(cfg Config) map[string]bool {
	return map[string]bool{"scam": true, "sexual": cfg.NSFWDetection, "gore": cfg.GoreDetection, "violencia": cfg.ViolenceDetection, "sensible": cfg.SensitiveDetection, "OCR": cfg.OCRDetection}
}
func (m *Manager) infer(guild string, img image.Image, cfg Config) scan {
	r := scan{complete: map[string]bool{}}
	if m.Scanner == nil {
		r.failure = "modelo scam no disponible"
	} else if hit, err := m.Scanner.CompareGuild(guild, img); err != nil {
		r.failure = "fallo de comparación"
	} else {
		r.complete["scam"] = true
		if hit {
			r.scamMatch = true
			r.scamReason = ScamImageReason
		}
	}
	if cfg.NSFWDetection {
		if m.NSFW == nil {
			r.failure = "modelo NSFW no disponible"
		} else if hit, score, err := m.NSFW.Classify(img); err != nil || !(score >= 0 && score <= 1) {
			r.failure = "fallo NSFW"
		} else {
			r.complete["sexual"] = true
			r.sexual = hit && score >= nsfwCensorThreshold
			r.ambiguous = score >= 0.35 && !r.sexual
			if r.sexual {
				r.sexualEvidence = cropEvidence(img, 8, 60)
			}
		}
	}
	if cfg.GoreDetection || cfg.ViolenceDetection || cfg.SensitiveDetection {
		if m.graphic == nil {
			r.failure = "modelo gráfico no disponible"
		} else if scores, err := m.graphic.classify(img); err != nil {
			r.failure = "fallo de análisis gráfico"
		} else {
			r.graphic = scores.category(cfg)
			for _, label := range []string{"gore", "violencia", "sensible"} {
				r.complete[label] = true
			}
		}
	}
	if cfg.OCRDetection {
		if m.ocr == nil {
			r.failure = "OCR no disponible"
		} else if text, err := m.ocr(img); err != nil {
			r.failure = "fallo OCR"
		} else {
			r.complete["OCR"] = true
			r.ocrRisk = m.contentRisk(text)
			if cfg.SemanticDetection {
				if hit, failed := m.semanticReview(guild, text); failed {
					r.complete["OCR"] = false
					r.failure = semanticFailure
				} else if hit {
					r.ocrRisk = reviewThreshold
				}
			}
			for _, value := range []string{text, normalizedText(text)} {
				switch m.evaluateText(&discordgo.Message{Content: value}).reason {
				case ruleFailure:
					r.failure = ruleFailure
					r.complete["OCR"] = false
				case "":
				default:
					r.ocrRisk = reviewThreshold
				}
			}
		}
	}
	return r
}

type imagePolicy struct {
	cfg          Config
	risk         int
	textDecision textDecision
	textFailure  string
}

func (m *Manager) analyzeImages(s BotSession, msg *discordgo.Message, policy imagePolicy) {
	cfg := policy.cfg
	// Don't send anything when a text rule already determines the action.
	if policy.textDecision.reason != "" {
		cfg.DeepSeekScam = false
	}
	var urls []string
	for _, a := range msg.Attachments {
		if isImageAttachment(a) {
			urls = append(urls, a.URL)
		}
	}
	// Never keep the original message, attachment payload or text in the journal.
	meta := &discordgo.Message{GuildID: msg.GuildID, ID: msg.ID, ChannelID: msg.ChannelID, Author: &discordgo.User{ID: msg.Author.ID}}
	m.beginImages(meta.GuildID, cfg, len(urls))
	path, err := m.beginJournal(meta, len(urls))
	if err != nil {
		m.alert(s, meta, "registro de análisis no disponible")
	}
	finish := func(results []scan) {
		if m.resolve(s, meta, policy, results) && path != "" {
			if err := os.Remove(path); err != nil {
				m.alert(s, meta, "no se pudo cerrar el registro")
			}
		}
	}
	if len(msg.Attachments) <= 10 && m.imageJobs.submit(func() {
		results := make([]scan, len(urls))
		for i, url := range urls {
			for attempt := 0; attempt < 2; attempt++ {
				if attempt > 0 {
					time.Sleep(150 * time.Millisecond)
				}
				img, err := DownloadImage(url)
				if err != nil {
					results[i].failure = "no se pudo leer o procesar el adjunto"
					continue
				}
				results[i] = m.scanImage(meta.GuildID, img, cfg)
				// Only the first local match can use a paid check per event.
				if results[i].scamMatch {
					cfg.DeepSeekScam = false
				}
				break
			}
		}
		finish(results)
	}) {
		return
	}
	results := make([]scan, len(urls))
	for i := range results {
		results[i].failure = "capacidad agotada o cierre"
	}
	finish(results)
}

func (m *Manager) resolve(s BotSession, msg *discordgo.Message, policy imagePolicy, results []scan) bool {
	cfg := policy.cfg
	var sexual, ambiguous bool
	var sexualEvidence []byte
	var scamReason, failure, graphic string
	var ocr int
	for _, r := range results {
		m.endImage(msg.GuildID, cfg, r)
		sexual = sexual || r.sexual
		ambiguous = ambiguous || r.ambiguous
		if scamReason == "" {
			scamReason = r.scamReason
		}
		if len(sexualEvidence) == 0 && len(r.sexualEvidence) > 0 {
			sexualEvidence = r.sexualEvidence
		}
		if r.failure != "" {
			failure = r.failure
		}
		if r.graphic != "" && (graphic == "" || r.graphic == "GORE") {
			graphic = r.graphic
		}
		ocr = max(ocr, r.ocrRisk)
	}
	if failure != "" {
		m.alert(s, msg, failure)
	}
	// Only independent NSFW or text rules can authorize an action.
	if sexual {
		return !m.TakeAction(s, msg, "Contenido NSFW", 7*24*time.Hour, sexualEvidence).storeFailed
	}
	if policy.textDecision.reason != "" {
		return !m.TakeAction(s, msg, policy.textDecision.reason, policy.textDecision.timeout).storeFailed
	}
	if scamReason != "" {
		return m.review(s, msg, scamReason, true)
	}
	if failure != "" {
		return m.review(nil, msg, "ERROR · análisis incompleto: "+failure, true)
	}
	if policy.textFailure != "" {
		return m.review(nil, msg, policy.textFailure, true)
	}
	if graphic != "" {
		return m.review(s, msg, graphic+" · revisión visual", true)
	}
	if ambiguous {
		return m.review(s, msg, "SEXUAL · revisión visual", true)
	}
	if policy.risk+ocr >= reviewThreshold {
		return m.review(s, msg, "Posible estafa · texto/OCR", true)
	}
	return true
}
