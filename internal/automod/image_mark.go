package automod

import (
	"image"
	"math/bits"
	"slices"

	"golang.org/x/image/draw"
)

// detailHash keeps one bit per cell: whether it is brighter than its left
// neighbour. It survives recompression and resizing.
type detailHash [4]uint64

// Central zones at several scales line up a cropped or framed copy with its
// original.
var detailScales = [...]float64{1, .95, .9, .85, .8, .75, .7}

const (
	detailWidth, detailHeight = 16, 16
	// Of 256 bits. Measured with the scam catalog, web pages, code editors and
	// chats: at least 90 % of the copies with crops up to 10 % or frames up to
	// 6 % stay within this, and 5 of 1,815 pairs of different pictures do.
	maxDetailDistance = 28
	// Comparing whole pictures only: among 74,305 pairs, just versions of the
	// same one stay within this, like 93 % of the copies saved at JPEG 35.
	maxEqualDistance = 16
	// Plain pictures have almost no detail and would all look alike.
	minDetailBits = 24
)

type imageMark struct {
	pixels [32]byte
	detail [len(detailScales)]detailHash
}

func (h detailHash) distance(other detailHash) int {
	n := 0
	for i := range h {
		n += bits.OnesCount64(h[i] ^ other[i])
	}
	return n
}

func (h detailHash) plain() bool {
	n := h.distance(detailHash{})
	return n < minDetailBits || n > detailWidth*detailHeight-minDetailBits
}

// equal accepts the same picture recompressed or resized, never a crop.
func (m imageMark) equal(other imageMark) bool {
	a, b := m.detail[0], other.detail[0]
	return m.pixels == other.pixels || (!a.plain() && !b.plain() && a.distance(b) <= maxEqualDistance)
}

// samePictures compares whole messages. It is strong enough for a sanction:
// the same picture, or two that look alike when both messages carry several.
func samePictures(a, b []imageMark) bool {
	equal, alike := 0, 0
	for _, mark := range a {
		if slices.ContainsFunc(b, mark.equal) {
			equal++
		}
		if slices.ContainsFunc(b, mark.same) {
			alike++
		}
	}
	if min(len(a), len(b)) < 2 {
		return equal > 0 && len(a) == len(b)
	}
	return alike >= 2
}

// same also accepts crops and frames, so it can only ask for a review.
func (m imageMark) same(other imageMark) bool {
	if m.pixels == other.pixels {
		return true
	}
	whole, otherWhole := m.detail[0], other.detail[0]
	if whole.plain() || otherWhole.plain() {
		return false
	}
	for i := range detailScales {
		if m.detail[i].distance(otherWhole) <= maxDetailDistance || whole.distance(other.detail[i]) <= maxDetailDistance {
			return true
		}
	}
	return false
}

// pixels is the fingerprint of img, already known by the image cache.
func markImage(img image.Image, pixels [32]byte) imageMark {
	mark := imageMark{pixels: pixels}
	small := shrinkImage(img, 480)
	for i, scale := range detailScales {
		mark.detail[i] = hashDetail(small, zoneAt(small.Bounds(), scale, .5, .5))
	}
	return mark
}

func hashDetail(img image.Image, zone image.Rectangle) detailHash {
	cells := image.NewRGBA(image.Rect(0, 0, detailWidth+1, detailHeight))
	draw.CatmullRom.Scale(cells, cells.Bounds(), img, zone, draw.Src, nil)
	luma := func(x, y int) int {
		c := cells.RGBAAt(x, y)
		return 299*int(c.R) + 587*int(c.G) + 114*int(c.B)
	}
	var h detailHash
	for y := range detailHeight {
		for x := range detailWidth {
			if bit := y*detailWidth + x; luma(x+1, y)/1000 > luma(x, y)/1000 {
				h[bit/64] |= 1 << (bit % 64)
			}
		}
	}
	return h
}

// zoneAt returns a zone with the given share of each side, placed between the
// left and top edges (0) and the right and bottom ones (1).
func zoneAt(b image.Rectangle, scale, left, top float64) image.Rectangle {
	w, h := max(1, int(float64(b.Dx())*scale)), max(1, int(float64(b.Dy())*scale))
	x, y := b.Min.X+int(float64(b.Dx()-w)*left), b.Min.Y+int(float64(b.Dy()-h)*top)
	return image.Rect(x, y, x+w, y+h)
}
