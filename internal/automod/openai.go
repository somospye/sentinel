package automod

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	openAIURL     = "https://api.openai.com/v1/moderations"
	openAITimeout = 4 * time.Second
	openAIName    = "OpenAI"
)

var errOpenAIPaused = errors.New("OpenAI en pausa")

// openAI looks for sexual content in pictures. It tries every key before giving
// up: only then does the local model decide.
type openAI struct {
	url    string
	client *http.Client
	slots  chan struct{}
	keys   []string
	mu     sync.Mutex
	paused []time.Time // until when each key is not used
}

// newOpenAI returns nil without a key: the local model then does everything.
func newOpenAI(keys ...string) *openAI {
	o := &openAI{url: openAIURL, slots: make(chan struct{}, 4), client: &http.Client{
		Timeout:       openAITimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	for _, key := range keys {
		if key = strings.TrimSpace(key); key != "" && !slices.Contains(o.keys, key) {
			o.keys = append(o.keys, key)
		}
	}
	if len(o.keys) == 0 {
		return nil
	}
	o.paused = make([]time.Time, len(o.keys))
	return o
}

// key returns the first usable key, or -1.
func (o *openAI) key(now time.Time) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.IndexFunc(o.paused, func(until time.Time) bool { return !now.Before(until) })
}

func (o *openAI) pausedAt(now time.Time) bool { return o.key(now) < 0 }

// pause leaves a key aside for a while, so that an outage, a limit or a wrong
// key does not cost a failed request per picture.
func (o *openAI) pause(i int, wait time.Duration, cause error) {
	o.mu.Lock()
	o.paused[i] = time.Now().Add(wait)
	o.mu.Unlock()
	log.Printf("OpenAI: clave %d en pausa durante %s: %v", i+1, wait, cause)
}

// sexual tells whether OpenAI sees sexual content in a picture. Only the
// reduced picture is sent: no names, IDs, file names or links.
func (o *openAI) sexual(img image.Image) (bool, float64, error) {
	if o.pausedAt(time.Now()) {
		return false, 0, errOpenAIPaused
	}
	select {
	case o.slots <- struct{}{}:
		defer func() { <-o.slots }()
	case <-time.After(openAITimeout):
		return false, 0, errors.New("demasiadas consultas a la vez")
	}
	data := evidenceImage(img)
	if len(data) == 0 {
		return false, 0, errors.New("imagen sin codificar")
	}
	body, err := json.Marshal(map[string]any{"model": "omni-moderation-latest", "input": []any{map[string]any{
		"type": "image_url", "image_url": map[string]string{"url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(data)},
	}}})
	if err != nil {
		return false, 0, err
	}
	err = errOpenAIPaused
	for range o.keys {
		i := o.key(time.Now())
		if i < 0 {
			break
		}
		var hit bool
		var score float64
		var wait time.Duration
		if hit, score, wait, err = o.ask(o.keys[i], body); err == nil {
			return hit, score, nil
		}
		if wait == 0 {
			break // the picture is the problem, not the key
		}
		o.pause(i, wait, err)
	}
	return false, 0, err
}

// ask makes one request. After an error, wait tells how long to leave the key.
func (o *openAI) ask(key string, body []byte) (hit bool, score float64, wait time.Duration, err error) {
	req, err := http.NewRequest(http.MethodPost, o.url, bytes.NewReader(body))
	if err != nil {
		return false, 0, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	res, err := o.client.Do(req)
	if err != nil {
		return false, 0, time.Minute, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		err = fmt.Errorf("respondió %d", res.StatusCode)
		switch {
		case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
			return false, 0, time.Hour, err
		case res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500:
			wait = time.Minute
			if seconds, bad := strconv.Atoi(res.Header.Get("Retry-After")); bad == nil && seconds > 0 {
				wait = min(time.Duration(seconds)*time.Second, time.Hour)
			}
		}
		return false, 0, wait, err
	}
	var reply struct {
		Results []struct {
			Categories map[string]bool    `json:"categories"`
			Scores     map[string]float64 `json:"category_scores"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&reply); err != nil {
		return false, 0, time.Minute, err
	}
	if len(reply.Results) == 1 {
		flagged, known := reply.Results[0].Categories["sexual"]
		score, scored := reply.Results[0].Scores["sexual"]
		if known && scored {
			return flagged, score, 0, nil
		}
	}
	return false, 0, time.Minute, errors.New("respuesta incompleta")
}
