package automod

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Separate from cases: a missed message may have no case, and a report must
// never create a case that would prevent a later moderation decision.
type feedback struct {
	Kind, Reviewer string
	At             time.Time
}

func (m *Manager) RecordFeedback(guild, id, actor, kind string) error {
	if !validID(id) || !validID(actor) || (kind != "fp" && kind != "fn") {
		return errors.New("reporte no válido")
	}
	_, _, err := m.feedback(guild, id, feedback{kind, actor, time.Now().UTC()})
	return err
}
func (m *Manager) feedbackCounts(guild string) (int, int, error) {
	return m.feedback(guild, "", feedback{})
}
func (m *Manager) feedback(guild, id string, item feedback) (fp, fn int, err error) {
	err = m.cases.transact(guild, func(_ map[string]Case) (bool, error) {
		path := filepath.Join(m.cases.dir, guild+".feedback.json")
		reports := map[string]feedback{}
		b, e := os.ReadFile(path)
		if e == nil {
			if json.Unmarshal(b, &reports) != nil || reports == nil {
				return false, errors.New("reportes ilegibles")
			}
		} else if !os.IsNotExist(e) {
			return false, e
		}
		if id != "" {
			reports[id] = item
		}
		dirty := id != ""
		cutoff := time.Now().Add(-90 * 24 * time.Hour)
		for k, r := range reports {
			if r.At.Before(cutoff) {
				delete(reports, k)
				dirty = true
				continue
			}
			if r.Kind == "fp" {
				fp++
			} else if r.Kind == "fn" {
				fn++
			}
		}
		if dirty {
			return false, writeJSON(path, reports)
		}
		return false, nil
	})
	return
}
