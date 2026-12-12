package automod

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"strings"
	"time"
)

func (m *Manager) LoadActivity() {
	b, err := os.ReadFile(m.activityPath)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var loaded map[string]time.Time
	if err == nil {
		err = json.Unmarshal(b, &loaded)
		if err == nil && loaded == nil {
			err = errors.New("actividad nula")
		}
	}
	if err != nil {
		m.activityErr = err
		log.Printf("Actividad no válida; guardado bloqueado: %v", err)
		return
	}
	for key, t := range loaded {
		if strings.Contains(key, ":") && time.Since(t) <= 7*24*time.Hour {
			m.LastActivity[key] = t
		}
	}
}
func (m *Manager) flushActivity() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.activityDirty || m.activityErr != nil {
		return
	}
	if err := writeJSON(m.activityPath, m.LastActivity); err != nil {
		log.Printf("Guardar actividad: %v", err)
		return
	}
	m.activityDirty = false
}
func (m *Manager) TrackActivity(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			m.flushActivity()
		case <-stop:
			m.flushActivity()
			return
		}
	}
}
