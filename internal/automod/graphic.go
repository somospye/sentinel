package automod

import (
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/image/draw"
	"image"
	"math"
	"os"
	"sync"

	ort "github.com/yalue/onnxruntime_go"
)

// CLIP similarities are not probabilities. Compare against neutral controls
// and require a clear positive margin: a category that is merely close to the
// neutral control is not evidence and must not generate review cases.
const visualMargin = 0.02

type visualScores map[string]float32

func (v visualScores) category(c Config) string {
	neutral, ok := v["neutral"]
	if !ok {
		return ""
	}
	for _, p := range []struct {
		key, reason string
		enabled     bool
	}{
		{"gore", "GORE", c.GoreDetection}, {"violence", "VIOLENCIA", c.ViolenceDetection}, {"sensitive", "SENSIBLE", c.SensitiveDetection},
	} {
		if score, exists := v[p.key]; exists && p.enabled && score-neutral >= visualMargin {
			return p.reason
		}
	}
	return ""
}

type graphicClassifier interface {
	classify(image.Image) (visualScores, error)
	Close()
}
type clipSafety struct {
	mu            sync.Mutex
	vectors       map[string][][]float32
	session       *ort.AdvancedSession
	input, output *ort.Tensor[float32]
}

func newGraphicDetector() (*clipSafety, error) {
	data, err := os.ReadFile("models/clip_safety.json")
	if err != nil {
		return nil, err
	}
	d := &clipSafety{}
	if err = json.Unmarshal(data, &d.vectors); err != nil {
		return nil, err
	}
	for _, label := range []string{"neutral", "gore", "violence", "sensitive"} {
		if len(d.vectors[label]) == 0 {
			return nil, fmt.Errorf("faltan prototipos: %s", label)
		}
		for _, v := range d.vectors[label] {
			if len(v) != 512 || math.Abs(float64(cosineSimilarity(v, v))-1) > 0.001 {
				return nil, errors.New("prototipo visual inválido")
			}
		}
	}
	if len(d.vectors) != 4 {
		return nil, errors.New("categoría visual inesperada")
	}
	d.input, err = ort.NewEmptyTensor[float32](ort.NewShape(1, 3, 224, 224))
	if err != nil {
		return nil, err
	}
	d.output, err = ort.NewEmptyTensor[float32](ort.NewShape(1, 512))
	if err != nil {
		d.input.Destroy()
		return nil, err
	}
	d.session, err = ort.NewAdvancedSession("models/clip_safety.onnx", []string{"pixel_values"}, []string{"image_embeds"}, []ort.Value{d.input}, []ort.Value{d.output}, nil)
	if err != nil {
		d.input.Destroy()
		d.output.Destroy()
		return nil, err
	}
	return d, nil
}
func (d *clipSafety) Close() { d.session.Destroy(); d.input.Destroy(); d.output.Destroy() }
func (d *clipSafety) classify(img image.Image) (visualScores, error) {
	b := img.Bounds()
	side := min(b.Dx(), b.Dy())
	start := b.Min.Add(image.Pt((b.Dx()-side)/2, (b.Dy()-side)/2))
	square := image.NewRGBA(image.Rect(0, 0, 224, 224))
	draw.CatmullRom.Scale(square, square.Bounds(), img, image.Rectangle{Min: start, Max: start.Add(image.Pt(side, side))}, draw.Src, nil)
	d.mu.Lock()
	defer d.mu.Unlock()
	data := d.input.GetData()
	mean := [3]float32{0.48145466, 0.4578275, 0.40821073}
	std := [3]float32{0.26862954, 0.26130258, 0.27577711}
	for i := range 224 * 224 {
		for ch := range 3 {
			data[ch*224*224+i] = (float32(square.Pix[4*i+ch])/255 - mean[ch]) / std[ch]
		}
	}
	if err := d.session.Run(); err != nil {
		return nil, err
	}
	v := d.output.GetData()
	normalize(v)
	if n := cosineSimilarity(v, v); !(n > 0.999 && n < 1.001) {
		return nil, errors.New("vector visual inválido")
	}
	scores := visualScores{}
	for label, prototypes := range d.vectors {
		scores[label] = -1
		for _, p := range prototypes {
			scores[label] = max(scores[label], cosineSimilarity(v, p))
		}
	}
	return scores, nil
}
