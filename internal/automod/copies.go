package automod

import "image"

const copyModelPath = "models/sscd.onnx"

// SSCD similarity against the scam catalog. Over 520 ordinary screenshots and
// photos the highest value was 0.39. Crops of 10 %, frames and recompressed
// copies stay above 0.75; a scam shown inside another screenshot, above 0.50.
const (
	copyMatch  = 0.75 // same action as an exact reference
	copyReview = 0.50 // asks a person
	copyZoom   = 0.25 // worth looking at parts of the picture
	copyZone   = 0.60 // share of each side that a part covers
)

const similarReason = "Posible copia de una estafa conocida"

// copyScanner is optional: without the model, only near-identical references match.
type copyScanner interface {
	CopyScore(guild string, img image.Image) (float32, error)
}

func (c *CLIPScanner) CopyScore(guild string, img image.Image) (float32, error) {
	if c.copies == nil {
		return 0, nil
	}
	img = shrinkImage(img, evidenceSide)
	b := img.Bounds()
	best, err := c.copyScore(guild, img, b)
	if err != nil || best < copyZoom || best >= copyMatch || min(b.Dx(), b.Dy()) < c.copies.side {
		return best, err
	}
	for _, at := range [][2]float64{{.5, .5}, {0, 0}, {1, 0}, {0, 1}, {1, 1}} {
		score, err := c.copyScore(guild, img, zoneAt(b, copyZone, at[0], at[1]))
		if err != nil {
			return 0, err
		}
		if best = max(best, score); best >= copyMatch {
			break
		}
	}
	return best, nil
}

func (c *CLIPScanner) copyScore(guild string, img image.Image, zone image.Rectangle) (float32, error) {
	v, err := c.copies.RunZone(img, zone)
	if err != nil {
		return 0, err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var best float32
	for _, catalog := range [][]ScamImage{c.scamImages, c.guildImages[guild]} {
		for _, ref := range catalog {
			if len(ref.Copy) == len(v) {
				best = max(best, cosineSimilarity(v, ref.Copy))
			}
		}
	}
	return best, nil
}

// reference computes every vector needed to recognize a catalog image later.
func (c *CLIPScanner) reference(name string, img image.Image) (ScamImage, error) {
	ref := ScamImage{Name: name}
	var err error
	if ref.Embedding, err = c.session.Run(img); err == nil && c.copies != nil {
		ref.Copy, err = c.copies.Run(img)
	}
	return ref, err
}

func (m *Manager) matchScam(guild string, img image.Image) (scam, similar bool, err error) {
	if scam, err = m.Scanner.CompareGuild(guild, img); scam || err != nil {
		return scam, false, err
	}
	scanner, ok := m.Scanner.(copyScanner)
	if !ok {
		return false, false, nil
	}
	score, err := scanner.CopyScore(guild, img)
	return score >= copyMatch, score >= copyReview && score < copyMatch, err
}
