package automod

import (
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	ort "github.com/yalue/onnxruntime_go"
)

type ScamImage struct {
	Name      string
	Embedding []float32
	Copy      []float32 // SSCD vector; empty without that model
}

type ImageScanner interface {
	CompareGuild(guild string, img image.Image) (bool, error)
	LoadScamImages(dir string) error
	Close()
}

type CLIPScanner struct {
	scamImages   []ScamImage
	guildImages  map[string][]ScamImage
	referenceErr error
	guildErrors  map[string]error
	mu           sync.RWMutex

	session *AdvancedSessionWrapper
	copies  *AdvancedSessionWrapper // SSCD; nil if the model is not installed
}

// AdvancedSessionWrapper turns a square image into a normalized vector.
type AdvancedSessionWrapper struct {
	side         int
	session      *ort.AdvancedSession
	inputTensor  *ort.Tensor[float32]
	outputTensor *ort.Tensor[float32]
	mu           sync.Mutex
}

func SessionWrapper() (*AdvancedSessionWrapper, error) {
	return newEmbeddingSession("models/efficientnet_lite0_Opset17.onnx", "x", "505", 224, 1000)
}

func (s *AdvancedSessionWrapper) Run(img image.Image) ([]float32, error) {
	return s.RunZone(img, img.Bounds())
}

func (s *AdvancedSessionWrapper) RunZone(img image.Image, zone image.Rectangle) ([]float32, error) {
	data := preprocess(img, zone, s.side)

	s.mu.Lock()
	defer s.mu.Unlock()

	copy(s.inputTensor.GetData(), data)

	if err := s.session.Run(); err != nil {
		return nil, err
	}

	embedding := s.outputTensor.GetData()
	out := make([]float32, len(embedding))
	copy(out, embedding)
	normalize(out)
	return out, nil
}

func (s *AdvancedSessionWrapper) Close() {
	s.session.Destroy()
	s.inputTensor.Destroy()
	s.outputTensor.Destroy()
}

func CLIPScan() *CLIPScanner {
	session, err := SessionWrapper()
	if err != nil {
		fmt.Printf("Modelo de imágenes no disponible: %v\n", err)
		return nil
	}
	copies, err := newEmbeddingSession(copyModelPath, "image", "embedding", 320, 512)
	if err != nil {
		fmt.Printf("Comparación de recortes y marcos no disponible: %v\n", err)
	}
	return &CLIPScanner{
		scamImages:  []ScamImage{},
		guildImages: make(map[string][]ScamImage),
		guildErrors: make(map[string]error),
		session:     session,
		copies:      copies,
	}
}

func (c *CLIPScanner) Close() {
	c.session.Close()
	if c.copies != nil {
		c.copies.Close()
	}
}

func (c *CLIPScanner) LoadScamImages(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		c.mu.Lock()
		c.referenceErr = err
		c.mu.Unlock()
		return err
	}

	var loaded []ScamImage
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		img, err := loadImage(filepath.Join(dir, entry.Name()))
		var ref ScamImage
		if err == nil {
			ref, err = c.reference(entry.Name(), img)
		}
		if err != nil {
			c.mu.Lock()
			c.referenceErr = err
			c.mu.Unlock()
			return err
		}
		loaded = append(loaded, ref)
	}
	c.mu.Lock()
	c.scamImages = loaded
	c.referenceErr = nil
	c.mu.Unlock()

	fmt.Printf("Cargadas %d imágenes de scam (CLIP)\n", len(loaded))
	return nil
}

func (c *CLIPScanner) CompareGuild(guild string, img image.Image) (bool, error) {
	emb, err := c.session.Run(img)
	if err != nil {
		return false, err
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.referenceErr != nil {
		return false, c.referenceErr
	}
	if err := c.guildErrors[guild]; err != nil {
		return false, err
	}
	for _, catalog := range [][]ScamImage{c.scamImages, c.guildImages[guild]} {
		for _, ref := range catalog {
			if cosineSimilarity(emb, ref.Embedding) > 0.95 {
				return true, nil
			}
		}
	}
	return false, nil
}

const nsfwModelPath = "models/vit_nsfw.onnx"

type NSFWClassifier interface {
	Classify(image.Image) (bool, float32, error)
	Close()
}

type NSFWDetector struct {
	session      *ort.AdvancedSession
	inputTensor  *ort.Tensor[float32]
	outputTensor *ort.Tensor[float32]
	mu           sync.Mutex
}

func NewNSFWDetector() (*NSFWDetector, error) {
	inputData := make([]float32, 3*384*384)
	session, inputTensor, outputTensor, err := createNSFWSession(inputData)
	if err != nil {
		return nil, err
	}
	return &NSFWDetector{
		session:      session,
		inputTensor:  inputTensor,
		outputTensor: outputTensor,
	}, nil
}

func (d *NSFWDetector) Close() {
	d.session.Destroy()
	d.inputTensor.Destroy()
	d.outputTensor.Destroy()
}

func (d *NSFWDetector) Classify(img image.Image) (bool, float32, error) {
	data := preprocessNSFW(img)

	d.mu.Lock()
	defer d.mu.Unlock()

	copy(d.inputTensor.GetData(), data)
	if err := d.session.Run(); err != nil {
		return false, 0, err
	}

	logits := d.outputTensor.GetData()
	// Softmax sobre las 2 clases: 0=sfw, 1=nsfw
	max := logits[0]
	if logits[1] > max {
		max = logits[1]
	}
	e0 := float32(math.Exp(float64(logits[0] - max)))
	e1 := float32(math.Exp(float64(logits[1] - max)))
	nsfwScore := e1 / (e0 + e1)

	return nsfwScore >= 0.5, nsfwScore, nil
}

func createNSFWSession(imageData []float32) (*ort.AdvancedSession, *ort.Tensor[float32], *ort.Tensor[float32], error) {
	inputShape := ort.NewShape(1, 3, 384, 384)
	outputShape := ort.NewShape(1, 2)

	inputTensor, err := ort.NewTensor(inputShape, imageData)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("creando tensor input NSFW: %w", err)
	}

	outputTensor, err := ort.NewEmptyTensor[float32](outputShape)
	if err != nil {
		inputTensor.Destroy()
		return nil, nil, nil, fmt.Errorf("creando tensor output NSFW: %w", err)
	}

	session, err := ort.NewAdvancedSession(
		nsfwModelPath,
		[]string{"pixel_values"},
		[]string{"logits"},
		[]ort.Value{inputTensor},
		[]ort.Value{outputTensor},
		nil,
	)
	if err != nil {
		inputTensor.Destroy()
		outputTensor.Destroy()
		return nil, nil, nil, fmt.Errorf("creando sesión NSFW: %w", err)
	}

	return session, inputTensor, outputTensor, nil
}

func preprocessNSFW(img image.Image) []float32 {
	img = resizeImage(img, 384, 384)

	data := make([]float32, 3*384*384)
	for y := 0; y < 384; y++ {
		for x := 0; x < 384; x++ {
			r, g, b, _ := img.At(x, y).RGBA()

			rf := float32(r>>8)/255/0.5 - 1
			gf := float32(g>>8)/255/0.5 - 1
			bf := float32(b>>8)/255/0.5 - 1

			idx := y*384 + x
			data[idx] = rf
			data[384*384+idx] = gf
			data[2*384*384+idx] = bf
		}
	}
	return data
}

func preprocess(img image.Image, zone image.Rectangle, side int) []float32 {
	img = resizeZone(img, zone, side, side)

	data := make([]float32, 3*side*side)

	mean := []float32{0.485, 0.456, 0.406}
	std := []float32{0.229, 0.224, 0.225}

	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			r, g, b, _ := img.At(x, y).RGBA()

			rf := float32(r>>8) / 255
			gf := float32(g>>8) / 255
			bf := float32(b>>8) / 255

			rf = (rf - mean[0]) / std[0]
			gf = (gf - mean[1]) / std[1]
			bf = (bf - mean[2]) / std[2]

			idx := y*side + x
			data[idx] = rf
			data[side*side+idx] = gf
			data[2*side*side+idx] = bf
		}
	}
	return data
}

func newEmbeddingSession(model, input, output string, side, length int64) (*AdvancedSessionWrapper, error) {
	inputTensor, err := ort.NewEmptyTensor[float32](ort.NewShape(1, 3, side, side))
	if err != nil {
		return nil, err
	}

	outputTensor, err := ort.NewEmptyTensor[float32](ort.NewShape(1, length))
	if err != nil {
		inputTensor.Destroy()
		return nil, err
	}

	session, err := ort.NewAdvancedSession(
		model,
		[]string{input},
		[]string{output},
		[]ort.Value{inputTensor},
		[]ort.Value{outputTensor},
		nil,
	)
	if err != nil {
		inputTensor.Destroy()
		outputTensor.Destroy()
		return nil, err
	}

	return &AdvancedSessionWrapper{side: int(side), session: session, inputTensor: inputTensor, outputTensor: outputTensor}, nil
}

func normalize(v []float32) {
	var sum float32
	for _, x := range v {
		sum += x * x
	}
	norm := float32(math.Sqrt(float64(sum)))
	if norm == 0 {
		return
	}
	for i := range v {
		v[i] /= norm
	}
}

func cosineSimilarity(a, b []float32) float32 {
	var sum float32
	for i := range a {
		sum += a[i] * b[i]
	}
	return sum
}

func GetSharedLibPath() string {
	var libName string
	if runtime.GOOS == "windows" {
		libName = "onnxruntime.dll"
	} else {
		libName = "libonnxruntime.so"
	}

	var candidates []string

	// CWD primero: cubre `go run` y correr el binario desde la raíz del repo
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(cwd, "runtime", libName))
	}

	// Fallback: directorio del ejecutable (layout de deploy)
	if exePath, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exePath), "runtime", libName))
	}

	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}

	// Último recurso: dejar que el loader busque en PATH / dir del exe
	return libName
}
