package automod

import (
	"cmp"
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

type scan struct {
	mark                    imageMark
	scam, sexual, ambiguous bool
	similar                 bool
	scamEvidence            []byte
	sexualEvidence          []byte
	graphic                 string
	ocrRisk                 int
	failure                 string
	complete                map[string]bool
	reserve                 bool // never cached: OpenAI decides when it is back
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
	result.mark = markImage(img, key.pixels)
	if result.failure == "" && !result.reserve {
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
	} else if scam, similar, err := m.matchScam(guild, img); err != nil {
		r.failure = "fallo de comparación"
	} else {
		r.scam, r.similar = scam, similar
		r.complete["scam"] = true
		if scam {
			r.scamEvidence = evidenceImage(img)
		}
	}
	if cfg.NSFWDetection {
		// A known scam is kicked at once: it does not wait for OpenAI.
		if v, err := m.judgeNSFW(guild, img, cfg.OpenAIDetection && !r.scam); err != nil {
			r.failure = err.Error()
		} else {
			r.complete["sexual"] = true
			r.sexual, r.ambiguous, r.reserve = v.remove, v.review, v.reserve
			if r.sexual {
				r.sexualEvidence = blurredEvidence(img)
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
	bait         bool   // a very short message edited into several images or links
	review       string // repetition that is not enough for a sanction
	flagged      string // opinion of Discord's scanner
	forwarded    bool
	act          bool // copies of the images in other channels may be removed
	load         cargo
}

func (m *Manager) analyzeImages(s BotSession, msg *discordgo.Message, policy imagePolicy) {
	cfg, pictures := policy.cfg, policy.load.pictures
	// Never keep the original message, attachment payload or text in the journal.
	meta := &discordgo.Message{GuildID: msg.GuildID, ID: msg.ID, ChannelID: msg.ChannelID, Author: &discordgo.User{ID: msg.Author.ID}}
	m.beginImages(meta.GuildID, cfg, len(pictures))
	path, err := m.beginJournal(meta, len(pictures))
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
	if len(pictures) <= 10 && m.imageJobs.submit(func() {
		results := make([]scan, len(pictures))
		rest := cfg
		for i, pic := range pictures {
			if i > 0 && results[i-1].scam {
				rest.OpenAIDetection = false // the kick does not wait for the other pictures
			}
			for attempt := 0; attempt < 2; attempt++ {
				if attempt > 0 {
					time.Sleep(150 * time.Millisecond)
				}
				img, partial, err := pic.open()
				if err != nil {
					// An attachment that cannot be seen needs a person. A link
					// does not: it was never part of the message.
					if !pic.linked {
						results[i].failure = imageFailure(err)
					}
					continue
				}
				results[i] = m.scanImage(meta.GuildID, img, rest)
				if results[i].failure != "" {
					// Retry failed inference once, without downloading the pixels again.
					results[i] = m.scanImage(meta.GuildID, img, rest)
				}
				if partial != nil && !pic.linked && results[i].failure == "" {
					results[i].failure = imageFailure(partial)
				}
				break
			}
		}
		finish(results)
	}) {
		return
	}
	results := make([]scan, len(pictures))
	for i := range results {
		results[i].failure = "capacidad agotada o cierre"
	}
	finish(results)
}

func (m *Manager) resolve(s BotSession, msg *discordgo.Message, policy imagePolicy, results []scan) bool {
	cfg := policy.cfg
	var scam, similar, sexual, ambiguous bool
	var marks []imageMark
	var scamEvidence, sexualEvidence []byte
	var failure, graphic string
	var ocr int
	for _, r := range results {
		m.endImage(msg.GuildID, cfg, r)
		scam = scam || r.scam
		similar = similar || r.similar
		if r.mark != (imageMark{}) {
			marks = append(marks, r.mark)
		}
		sexual = sexual || r.sexual
		ambiguous = ambiguous || r.ambiguous
		if len(scamEvidence) == 0 && len(r.scamEvidence) > 0 {
			scamEvidence = r.scamEvidence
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
	seen := m.spread.pictures(msg, marks, policy.act, time.Now())
	// The campaign already removed this message. Only a catalog match, which
	// also kicks the member, adds something.
	if !scam && !seen.decided() && m.spread.handledBy(msg) != "" {
		return true
	}
	// Whoever forwards a scam may be reporting it: only its repetition counts.
	kick := scam && !policy.forwarded
	if !kick && seen.joined != "" {
		m.removeCopy(s, msg, seen.joined)
		return true
	}
	if !kick && len(seen.campaign) > 0 {
		if m.stopCampaign(s, msg, seen, policy.load, func(pictures []picture) evidence { return m.campaignPictures(msg.GuildID, cfg, pictures) }) {
			return true
		}
		m.spread.release(msg)
	}
	if failure != "" {
		m.alert(s, msg, failure)
	}
	// A reference match is confirmed evidence even if another optional
	// detector failed. Scam and NSFW always take their direct action first.
	if kick {
		return m.HandleScam(s, msg, ScamImageReason, scamEvidence)
	}
	if scam {
		return m.review(s, msg, ScamImageReason+" · mensaje reenviado", true)
	}
	// NSFW only removes the message. A text rule broken by the same message
	// keeps its own timeout.
	if sexual {
		return !m.TakeAction(s, msg, "Contenido NSFW", policy.textDecision.timeout, sexualEvidence).storeFailed
	}
	if policy.textDecision.reason != "" {
		return !m.TakeAction(s, msg, policy.textDecision.reason, policy.textDecision.timeout).storeFailed
	}
	if policy.bait {
		saved := m.review(s, msg, baitReason, true)
		// Another edit may have removed the message while this was being saved.
		if into := m.spread.handledBy(msg); into != "" {
			if err := m.cases.absorb(msg.GuildID, into, []string{msg.ID}); err != nil {
				return false
			}
		}
		return saved
	}
	if similar {
		return m.review(s, msg, similarReason, true)
	}
	if policy.flagged != "" {
		return m.review(s, msg, policy.flagged, true)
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
	if reason := cmp.Or(seen.review, policy.review); reason != "" {
		return m.review(s, msg, reason, true)
	}
	return true
}
