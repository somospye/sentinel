package automod

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	ort "github.com/yalue/onnxruntime_go"
	"golang.org/x/text/unicode/norm"
)

const semanticFailure = "ERROR · análisis semántico incompleto"

// The pinned XLM-R tokenizer uses Unigram, not BPE. Find the most likely
// segmentation of each NFKC word, including the SentencePiece space marker.
type unigram map[string][2]float64 // token ID, log probability

func (v unigram) encode(text string) []int64 {
	var ids []int64
	type step struct {
		from  int
		id    int64
		score float64
	}
	for _, word := range strings.Fields(norm.NFKC.String(text)) {
		word = "▁" + word
		path := make([]step, len(word)+1)
		for start := range word {
			_, size := utf8.DecodeRuneInString(word[start:])
			// 48 bytes is the longest piece in the pinned vocabulary.
			for end := start + size; end <= min(len(word), start+48); end++ {
				p, ok := v[word[start:end]]
				if !ok || p[1] >= 0 {
					if end != start+size {
						continue
					}
					p = [2]float64{3, -30.3647518157959} // unk: minimum score minus ten
				}
				score := path[start].score + p[1]
				if path[end].score == 0 || score > path[end].score {
					path[end] = step{start, int64(p[0]), score}
				}
			}
		}
		base := len(ids)
		for i := len(word); i > 0; i = path[i].from {
			id := path[i].id
			if id != 3 || len(ids) == base || ids[len(ids)-1] != 3 {
				ids = append(ids, id)
			}
		}
		for l, r := base, len(ids)-1; l < r; l, r = l+1, r-1 {
			ids[l], ids[r] = ids[r], ids[l]
		}
	}
	return ids
}

type semanticModel struct {
	Vocab         unigram
	Risk, Control [][]float32
	mu            sync.RWMutex
	session       *ort.DynamicAdvancedSession
	slots         chan struct{}
}

func newSemanticModel() (*semanticModel, error) {
	if !ort.IsInitialized() {
		return nil, errors.New("ONNX no inicializado")
	}
	data, err := os.ReadFile("models/semantic.json")
	if err != nil {
		return nil, err
	}
	d := &semanticModel{slots: make(chan struct{}, 2)}
	if err = json.Unmarshal(data, d); err != nil {
		return nil, err
	}
	if len(d.Vocab) != 250002 || len(d.Risk) == 0 || len(d.Control) == 0 {
		return nil, errors.New("datos MiniLM incompletos")
	}
	for _, group := range [][][]float32{d.Risk, d.Control} {
		for _, v := range group {
			if !validEmbedding(v) {
				return nil, errors.New("prototipo MiniLM inválido")
			}
		}
	}
	opts, err := ort.NewSessionOptions()
	if err != nil {
		return nil, err
	}
	defer opts.Destroy()
	if err = opts.SetIntraOpNumThreads(2); err != nil {
		return nil, err
	}
	d.session, err = ort.NewDynamicAdvancedSession("models/semantic.onnx", []string{"input_ids", "attention_mask", "token_type_ids"}, []string{"last_hidden_state"}, opts)
	if err != nil {
		return nil, err
	}
	if _, err = d.classify("Hola mundo"); err != nil {
		d.close()
		return nil, err
	}
	return d, nil
}
func validEmbedding(v []float32) bool {
	n := cosineSimilarity(v, v)
	return len(v) == 384 && n > 0.999 && n < 1.001
}
func (d *semanticModel) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.session != nil {
		d.session.Destroy()
		d.session = nil
	}
}

// The model was trained with a 128-token context. Never silently truncate a
// message: scan overlapping windows or report a capacity failure for review.
func (d *semanticModel) classify(text string) (bool, error) {
	select {
	case d.slots <- struct{}{}:
		defer func() { <-d.slots }()
	default:
		return false, errors.New("MiniLM saturado")
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.session == nil || len(text) > 32768 {
		return false, errors.New("MiniLM no disponible o entrada excesiva")
	}
	ids := d.Vocab.encode(text)
	const window, stride = 126, 102
	if len(ids) > window+15*stride {
		return false, errors.New("demasiadas ventanas MiniLM")
	}
	for start := 0; start < len(ids); start += stride {
		end := min(start+window, len(ids))
		v, err := d.embed(ids[start:end])
		if err != nil {
			return false, err
		}
		nearest := func(group [][]float32) float32 {
			best := float32(-1)
			for _, p := range group {
				best = max(best, cosineSimilarity(v, p))
			}
			return best
		}
		risk := nearest(d.Risk)
		if risk >= 0.55 && risk-nearest(d.Control) >= 0.06 {
			return true, nil
		}
		if end == len(ids) {
			break
		}
	}
	return false, nil
}

func (d *semanticModel) embed(ids []int64) ([]float32, error) {
	length := int64(len(ids) + 2)
	shape := ort.NewShape(1, length)
	input, err := ort.NewEmptyTensor[int64](shape)
	if err != nil {
		return nil, err
	}
	defer input.Destroy()
	mask, err := ort.NewEmptyTensor[int64](shape)
	if err != nil {
		return nil, err
	}
	defer mask.Destroy()
	types, err := ort.NewEmptyTensor[int64](shape)
	if err != nil {
		return nil, err
	}
	defer types.Destroy()
	output, err := ort.NewEmptyTensor[float32](ort.NewShape(1, length, 384))
	if err != nil {
		return nil, err
	}
	defer output.Destroy()
	copy(input.GetData()[1:], ids)
	input.GetData()[length-1] = 2 // <s> = 0, </s> = 2
	for i := range mask.GetData() {
		mask.GetData()[i] = 1
	}
	if err = d.session.Run([]ort.Value{input, mask, types}, []ort.Value{output}); err != nil {
		return nil, err
	}
	// No padding: normalizing the sum is equivalent to normalizing the mean.
	v := make([]float32, 384)
	for i, x := range output.GetData() {
		v[i%384] += x
	}
	normalize(v)
	if !validEmbedding(v) {
		return nil, errors.New("vector MiniLM inválido")
	}
	return v, nil
}

func (m *Manager) semanticReview(guild, text string) (hit, failed bool) {
	if strings.TrimSpace(text) == "" {
		return false, false
	}
	failed = true
	if m.semantic != nil {
		var err error
		hit, err = m.semantic.classify(text)
		failed = err != nil
	}
	m.monitor.update(guild, func(c *coverage) {
		x := c.categories["semántica"]
		x.requested++
		if !failed {
			x.completed++
		}
		c.categories["semántica"] = x
	})
	return hit, failed
}
