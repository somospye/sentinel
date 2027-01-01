package automod

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// What staff answered about a sanctioned campaign.
const (
	VerdictScam  = "scam"
	VerdictClean = "clean"
)

var ErrDecided = errors.New("caso ya decidido")

// decide records the answer. Only the first one counts; from also lets the
// caller undo an answer that could not be completed.
func (cs *CaseStore) decide(guild, id, from, to, reviewer string) (decided Case, err error) {
	err = cs.transact(guild, func(all map[string]Case) (bool, error) {
		c, ok := all[id]
		if !ok {
			return false, errors.New("case not found")
		}
		if c.Verdict != from {
			return false, ErrDecided
		}
		c.Verdict, c.Reviewer, c.UpdatedAt = to, reviewer, time.Now().UTC()
		all[id] = c
		decided = c.copy()
		return true, nil
	})
	return decided, err
}

// SaveScam adds the pictures of a notice and the links of its case to the scam
// list of this server. The sanction does not change.
func (m *Manager) SaveScam(guild, id, reviewer string, pictures []string) (string, error) {
	c, err := m.cases.decide(guild, id, "", VerdictScam, reviewer)
	if err != nil {
		return "", err
	}
	images := 0
	if len(pictures) > 0 {
		done := make(chan struct{})
		work := func() {
			defer close(done)
			for _, url := range pictures {
				if _, err := m.addReference(guild, url); err != nil {
					fmt.Printf("Referencia de estafa no guardada: %v\n", err)
					continue
				}
				images++
			}
		}
		if m.imageJobs.submit(work) {
			<-done
		}
	}
	links := len(c.Links)
	if links > 0 {
		if err := m.addScamLinks(guild, c.Links); err != nil {
			fmt.Printf("Enlaces de estafa no guardados: %v\n", err)
			links = 0
		}
	}
	if images+links == 0 {
		if _, err := m.cases.decide(guild, id, VerdictScam, "", ""); err != nil {
			fmt.Printf("Decisión sin deshacer: %v\n", err)
		}
		return "", errors.New("no se guardó ninguna imagen ni enlace")
	}
	var parts []string
	if len(pictures) > 0 {
		parts = append(parts, fmt.Sprintf("imágenes: %d de %d", images, len(pictures)))
	}
	if len(c.Links) > 0 {
		parts = append(parts, fmt.Sprintf("enlaces: %d de %d", links, len(c.Links)))
	}
	return "Guardado en la lista de estafas de este servidor · " + strings.Join(parts, " · "), nil
}

// NotScam leaves the lists alone and counts the case as a false positive.
func (m *Manager) NotScam(guild, id, reviewer string) error {
	c, err := m.cases.decide(guild, id, "", VerdictClean, reviewer)
	if err != nil {
		return err
	}
	m.spread.forget(guild, c.UserID)
	return m.RecordFeedback(guild, id, reviewer, "fp")
}
