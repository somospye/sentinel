package automod

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
)

// Case contains metadata only; message content, detail and evidence are never stored.
type Case struct {
	ReviewOnly bool `json:"review_only,omitempty"`
	MessageActions
	Kick      OperationStatus `json:"kick,omitempty"`
	ChannelID string          `json:"channel_id,omitempty"`
	ID        string          `json:"id"`
	GuildID   string          `json:"guild_id"`
	UserID    string          `json:"user_id"`
	Reason    string          `json:"reason"`
	Result    string          `json:"result"`
	Purge     *PurgeResult    `json:"purge,omitempty"`
	Status    string          `json:"status"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	Reviewer  string          `json:"reviewer,omitempty"`
	// Only for campaigns: links not listed as a scam yet, without the message
	// around them, and what staff answered about it.
	Links   []string `json:"links,omitempty"`
	Removed int      `json:"removed,omitempty"` // messages deleted in all channels
	Verdict string   `json:"verdict,omitempty"`
}
type CaseStore struct {
	dir string
	mu  sync.Mutex
	// Only the last file. Compare bytes, not timestamps, so we see revocations
	// even when a second writer replaces the file within one clock tick.
	guild   string
	raw     []byte
	decoded map[string]Case
}

func NewCaseStore(dir string) *CaseStore { return &CaseStore{dir: dir} }
func validID(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return len(s) <= 20
}

// withWriter uses a fail-closed cross-process lock. An orphan lock requires operator recovery.
func (cs *CaseStore) withWriter(guild string, fn func() error) error {
	if cs == nil || !validID(guild) {
		return errors.New("invalid guild or unavailable case store")
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if err := os.MkdirAll(cs.dir, 0700); err != nil {
		return err
	}
	lock := filepath.Join(cs.dir, guild+".lock")
	f, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("case store locked: %w", err)
	}
	f.Close()
	defer os.Remove(lock)
	return fn()
}

// Caller holds mu. writeJSON replaces a complete file; views need no .lock.
func (cs *CaseStore) read(guild string) (map[string]Case, error) {
	if !validID(guild) {
		return nil, errors.New("invalid guild")
	}
	b, err := os.ReadFile(filepath.Join(cs.dir, guild+".json"))
	if os.IsNotExist(err) {
		return map[string]Case{}, nil
	}
	if err != nil {
		return nil, err
	}
	if cs.guild == guild && bytes.Equal(cs.raw, b) {
		return cs.decoded, nil
	}
	var cases map[string]Case
	if err := json.Unmarshal(b, &cases); err != nil {
		return nil, err
	}
	if cases == nil {
		return nil, errors.New("invalid case data")
	}
	cs.guild, cs.raw, cs.decoded = guild, b, cases
	return cases, nil
}

func (cs *CaseStore) transact(guild string, fn func(map[string]Case) (bool, error)) error {
	return cs.withWriter(guild, func() error {
		cases, err := cs.read(guild)
		if err != nil {
			return err
		}
		changed, err := fn(cases)
		if !changed {
			return err
		}
		// The map now differs from disk even if the write fails.
		cs.guild, cs.raw, cs.decoded = "", nil, nil
		if err != nil {
			return err
		}
		cutoff := time.Now().Add(-90 * 24 * time.Hour)
		for id, c := range cases {
			if c.Status != "pending" && c.Status != "executing" && c.UpdatedAt.Before(cutoff) {
				delete(cases, id)
			}
		}
		return writeJSON(filepath.Join(cs.dir, guild+".json"), cases)
	})
}

var errDuplicateCase = errors.New("caso ya registrado")

// An edit invalidates any previous one-click action. The transition to
// executing checks the flag again under the same store lock.
func (cs *CaseStore) invalidateConfirmation(msg *discordgo.Message) (manual bool, err error) {
	err = cs.transact(msg.GuildID, func(all map[string]Case) (bool, error) {
		c, ok := all[msg.ID]
		manual = c.deletionFailed()
		if !ok || (c.Status != "pending" && c.Status != "discarded") || c.ReviewOnly {
			return false, nil
		}
		c.ReviewOnly = true
		c.Result = "El mensaje cambió. Verifica la versión actual; no se permite confirmar la acción anterior."
		c.UpdatedAt = time.Now().UTC()
		all[msg.ID] = c
		return true, nil
	})
	return manual, err
}

func (c Case) deletionFailed() bool {
	return c.Deletion == Rejected || c.Deletion == Unconfirmed
}

func (cs *CaseStore) create(c Case) error {
	return cs.transact(c.GuildID, func(all map[string]Case) (bool, error) {
		if !validID(c.ID) || !validID(c.UserID) {
			return false, errors.New("invalid case ID or user ID")
		}
		if old, ok := all[c.ID]; ok {
			if old.UserID != c.UserID || old.ChannelID != c.ChannelID {
				return false, errors.New("identidad de caso incoherente")
			}
			// A still-visible message can need a new review, not another sanction.
			if old.deletionFailed() {
				if c.Status != "pending" || (old.Status == "pending" && old.Reason == c.Reason) {
					return false, errDuplicateCase
				}
				old.Status, old.Reason, old.UpdatedAt = "pending", c.Reason, time.Now().UTC()
				old.ReviewOnly, old.Reviewer = true, ""
				all[c.ID] = old
				return true, nil
			}
			if !old.ReviewOnly || (old.Status != "pending" && old.Status != "discarded") {
				return false, errDuplicateCase
			}
			if c.Status == "pending" {
				// Never re-enable an old confirmation button for a newer revision.
				c.ReviewOnly = true
				if old.Status == "pending" && old.Reason == c.Reason {
					return false, errDuplicateCase
				}
			}
		}
		c.CreatedAt = time.Now().UTC()
		c.UpdatedAt = c.CreatedAt
		all[c.ID] = c
		return true, nil
	})
}

// Do not hand pointers into the cached snapshot to callers.
func (c Case) copy() Case {
	if c.Purge != nil {
		p := *c.Purge
		c.Purge = &p
	}
	if c.TimeoutUntil != nil {
		t := *c.TimeoutUntil
		c.TimeoutUntil = &t
	}
	c.Links = slices.Clone(c.Links)
	return c
}

func (cs *CaseStore) Get(guild, id string) (Case, error) {
	if cs == nil {
		return Case{}, errors.New("unavailable case store")
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	all, err := cs.read(guild)
	if err != nil {
		return Case{}, err
	}
	c, ok := all[id]
	if !ok {
		return Case{}, errors.New("case not found")
	}
	return c.copy(), nil
}

func (cs *CaseStore) List(guild, user string, pending bool) ([]Case, error) {
	if cs == nil {
		return nil, errors.New("unavailable case store")
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	all, err := cs.read(guild)
	if err != nil {
		return nil, err
	}
	var out []Case
	for _, c := range all {
		if (user == "" || c.UserID == user) && (!pending || c.Status == "pending") {
			out = append(out, c.copy())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}
func (cs *CaseStore) transition(guild, id, from, to, reviewer string, result ActionResult) error {
	return cs.transact(guild, func(all map[string]Case) (bool, error) {
		c, ok := all[id]
		if !ok || c.Status != from || (to == "executing" && c.ReviewOnly) {
			return false, errors.New("case unavailable or already handled")
		}
		c.Status = to
		c.Reviewer = reviewer
		if !c.deletionFailed() {
			c.Result, c.Purge = result.Summary, result.Purge
			c.MessageActions = result.MessageActions
			c.Kick = result.Kick
		}
		c.Removed = max(c.Removed, result.Removed)
		if len(result.Links) > 0 {
			c.Links = result.Links
		}
		c.UpdatedAt = time.Now().UTC()
		all[id] = c
		return true, nil
	})
}

// absorb closes the open reviews of messages that were removed with another case.
func (cs *CaseStore) absorb(guild, into string, ids []string) error {
	return cs.transact(guild, func(all map[string]Case) (bool, error) {
		changed := false
		for _, id := range ids {
			c, ok := all[id]
			if !ok || c.Status != "pending" {
				continue
			}
			c.Status, c.UpdatedAt = "closed", time.Now().UTC()
			c.Result = "Incluido en el caso `" + into + "`."
			all[id] = c
			changed = true
		}
		return changed, nil
	})
}

// Claim before Discord: after a crash we cannot infer whether the remote call ran.
func (m *Manager) startAction(s BotSession, msg *discordgo.Message, reason string) error {
	err := m.cases.create(Case{ID: msg.ID, ChannelID: msg.ChannelID, GuildID: msg.GuildID, UserID: msg.Author.ID, Reason: reason, Status: "executing", Result: "Acción en curso; comprobar en Discord si se interrumpe"})
	if err != nil && !errors.Is(err, errDuplicateCase) {
		fmt.Printf("Acción no iniciada: %v\n", err)
		m.alert(s, msg, "no se pudo abrir el caso; no se aplicaron sanciones")
	}
	return err
}

// A reference match is an immediate kick and cleanup. It is not subject to
// the review or legacy-image policies used by the uncertain detectors.
func (m *Manager) HandleScam(s BotSession, msg *discordgo.Message, reason string, evidence ...[]byte) bool {
	if msg == nil || msg.Author == nil {
		return false
	}
	return !m.KickAndPurge(s, msg, reason, evidence...).storeFailed
}
func (m *Manager) review(s BotSession, msg *discordgo.Message, reason string, manual bool) bool {
	if m.cases == nil {
		return false
	}
	if msg == nil || msg.Author == nil {
		fmt.Println("Revisión no disponible: caso no guardado")
		return false
	}
	err := m.cases.create(Case{ReviewOnly: manual, ID: msg.ID, ChannelID: msg.ChannelID, GuildID: msg.GuildID, UserID: msg.Author.ID, Reason: reason, Result: "No se aplicó ninguna sanción. Comprueba el mensaje original; si falta evidencia, deja el caso pendiente o descártalo.", Status: "pending"})
	if err != nil {
		if errors.Is(err, errDuplicateCase) {
			return true
		}
		fmt.Printf("Error guardando caso: %v\n", err)
		if s != nil {
			m.alert(s, msg, "no se pudo guardar la revisión")
		}
		return false
	}
	if s != nil {
		if channel := m.GetLogChannel(msg.GuildID); channel != "" {
			card := Card{
				Color: ColorReview, Icon: "report", Title: "Caso pendiente", Body: "<@" + msg.Author.ID + "> · " + reason,
				Small:   fmt.Sprintf("Sin sanción · caso `%s` · miembro `%s`", msg.ID, msg.Author.ID),
				Buttons: []discordgo.MessageComponent{caseButton(msg.ID, discordgo.PrimaryButton), JumpButton(msg.GuildID, msg.ChannelID, msg.ID)},
			}
			_, err = s.ChannelMessageSendComplex(channel, card.Message())
			if err != nil {
				fmt.Printf("Error notificando caso: %v\n", err)
			}
		}
	}
	return true
}
func (m *Manager) GetCase(guild, id string) (Case, error) { return m.cases.Get(guild, id) }
func (m *Manager) ListCases(guild, user string, pending bool) ([]Case, error) {
	return m.cases.List(guild, user, pending)
}
func (m *Manager) DiscardCase(guild, id, reviewer string) error {
	return m.cases.transition(guild, id, "pending", "discarded", reviewer, ActionResult{Summary: "Descartado"})
}

// ConfirmCase must only be called after fresh permission and hierarchy checks.
func (m *Manager) ConfirmCase(s BotSession, guild, id, reviewer string) error {
	c, err := m.GetCase(guild, id)
	if err != nil {
		return err
	}
	if c.ReviewOnly {
		return errors.New("solo revisión manual")
	}
	if err = m.cases.transition(guild, id, "pending", "executing", reviewer, ActionResult{Summary: "Kick solicitado; resultado incierto hasta completar"}); err != nil {
		return err
	}
	err = s.GuildMemberDelete(guild, c.UserID)
	result := ActionResult{Kick: operationStatus(err)}
	status := "failed"
	switch result.Kick {
	case Applied:
		status = "confirmed"
		result.Summary = "Kick aplicado (sin purga)"
	case Rejected:
		result.Summary = "Expulsión no aplicada: Discord rechazó la solicitud."
	case Unconfirmed:
		result.Summary = "Expulsión no confirmada. Comprueba el miembro en Discord antes de repetir la acción."
	}
	saveErr := m.cases.transition(guild, id, "executing", status, reviewer, result)
	if saveErr != nil {
		return fmt.Errorf("resultado incierto: %w", saveErr)
	}
	if err != nil {
		return fmt.Errorf("kick: %w", err)
	}
	return nil
}
