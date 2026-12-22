package automod

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

	EditedAt       time.Time `json:"edited_at,omitzero"`
	ReferenceMatch bool      `json:"reference_match,omitempty"`
	AlertChannelID string    `json:"alert_channel_id,omitempty"`
	AlertID        string    `json:"alert_id,omitempty"`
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
	_, err := cs.open(nil, c)
	return err
}

// A new case needs a notice. An edit to an open reference case reuses its alert.
func (cs *CaseStore) open(s BotSession, c Case) (opened time.Time, err error) {
	var previous Case
	err = cs.transact(c.GuildID, func(all map[string]Case) (bool, error) {
		if !validID(c.ID) || !validID(c.UserID) {
			return false, errors.New("invalid case ID or user ID")
		}
		if old, ok := all[c.ID]; ok {
			if old.UserID != c.UserID || old.ChannelID != c.ChannelID {
				return false, errors.New("identidad de caso incoherente")
			}
			if old.ReferenceMatch || c.ReferenceMatch {
				// Scans can finish out of order. No edit timestamp means the original post.
				if c.EditedAt.Before(old.EditedAt) || (old.ReferenceMatch && c.EditedAt.Equal(old.EditedAt)) {
					return false, errDuplicateCase
				}
			}
			if old.ReferenceMatch && old.Status == "pending" {
				if c.ReferenceMatch {
					old.EditedAt, old.UpdatedAt = c.EditedAt, time.Now().UTC()
					all[c.ID] = old
					return true, nil
				}
				if old.ID == c.ID && old.GuildID == c.GuildID {
					previous = old
				}
			}
			// A still-visible message can need a new review, not another sanction.
			if old.deletionFailed() {
				if c.Status != "pending" || (old.Status == "pending" && old.Reason == c.Reason) {
					return false, errDuplicateCase
				}
				old.Status, old.Reason, old.UpdatedAt = "pending", c.Reason, time.Now().UTC()
				old.ReviewOnly, old.Reviewer = true, ""
				old.ReferenceMatch, old.EditedAt = c.ReferenceMatch, c.EditedAt
				old.AlertChannelID, old.AlertID = "", ""
				opened = old.CreatedAt
				all[c.ID] = old
				return true, nil
			}
			reopen := old.Status == "discarded" || (old.ReferenceMatch && old.Status == "closed")
			if !old.ReviewOnly || (old.Status != "pending" && !reopen) {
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
		opened = time.Now().UTC()
		c.CreatedAt, c.UpdatedAt = opened, opened
		all[c.ID] = c
		return true, nil
	})
	// Only a committed replacement owns the old alert. Never call Discord under the lock.
	if err == nil && previous.AlertID != "" && !previous.RemoveAlert(s) {
		fmt.Printf("No se pudo retirar la alerta anterior del caso %s\n", c.ID)
	}
	return opened, err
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
		if !ok || c.Status != from || c.ReferenceMatch || (to == "executing" && c.ReviewOnly) {
			return false, errors.New("case unavailable or already handled")
		}
		c.Status = to
		c.Reviewer = reviewer
		if !c.deletionFailed() {
			c.Result, c.Purge = result.Summary, result.Purge
			c.MessageActions = result.MessageActions
			c.Kick = result.Kick
		}
		c.UpdatedAt = time.Now().UTC()
		all[id] = c
		return true, nil
	})
}

func messageCase(msg *discordgo.Message, reason, status string) Case {
	c := Case{ID: msg.ID, ChannelID: msg.ChannelID, GuildID: msg.GuildID, UserID: msg.Author.ID, Reason: reason, Status: status}
	if msg.EditedTimestamp != nil {
		c.EditedAt = msg.EditedTimestamp.UTC()
	}
	return c
}

// Claim before Discord: after a crash we cannot infer whether the remote call ran.
func (m *Manager) startAction(s BotSession, msg *discordgo.Message, reason string) error {
	c := messageCase(msg, reason, "executing")
	c.Result = "Acción en curso; comprobar en Discord si se interrumpe"
	_, err := m.cases.open(s, c)
	if err != nil && !errors.Is(err, errDuplicateCase) {
		fmt.Printf("Acción no iniciada: %v\n", err)
		m.alert(s, msg, "no se pudo abrir el caso; no se aplicaron sanciones")
	}
	return err
}

type reviewOptions struct{ manual, reference, silent bool }

func (m *Manager) review(s BotSession, msg *discordgo.Message, reason string, manual bool) bool {
	return m.queueReview(s, msg, reason, reviewOptions{manual: manual})
}

func (m *Manager) queueReview(s BotSession, msg *discordgo.Message, reason string, opts reviewOptions) bool {
	if m.cases == nil {
		return false
	}
	if msg == nil || msg.Author == nil {
		fmt.Println("Revisión no disponible: caso no guardado")
		return false
	}
	c := messageCase(msg, reason, "pending")
	c.ReviewOnly = opts.manual || opts.reference
	c.ReferenceMatch = opts.reference
	c.Result = "No se aplicó ninguna sanción. Comprueba el mensaje original; si falta evidencia, deja el caso pendiente o descártalo."
	if c.ReferenceMatch {
		c.Result = "Sin sanción. Comprueba si el mensaje promueve la estafa o advierte de ella."
	}
	opened, err := m.cases.open(s, c)
	if err != nil {
		if errors.Is(err, errDuplicateCase) {
			return true
		}
		fmt.Printf("Error guardando caso: %v\n", err)
		if s != nil && !opts.silent {
			m.alert(s, msg, "no se pudo guardar la revisión")
		}
		return false
	}
	channel := m.GetLogChannel(c.GuildID)
	if s == nil || opts.silent || channel == "" || opened.IsZero() {
		return true
	}
	text := fmt.Sprintf("Caso pendiente: `%s` · usuario `%s`", c.ID, c.UserID)
	if c.ReferenceMatch {
		text = fmt.Sprintf("**Posible estafa** · Caso `%s`\n%s Revisa el mensaje original.", c.ID, c.Reason)
	}
	view := discordgo.Button{Label: "Ver caso", Style: discordgo.PrimaryButton, CustomID: "case:view:" + c.ID}
	alert, err := s.ChannelMessageSendComplex(channel, &discordgo.MessageSend{
		Content: text, Components: []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{view}}},
	})
	if err == nil && c.ReferenceMatch {
		err = m.cases.recordAlert(s, c, opened, channel, alert)
	}
	if err != nil {
		fmt.Printf("Error notificando caso %s: %v\n", c.ID, err)
	}
	return true
}

func (cs *CaseStore) recordAlert(s BotSession, c Case, opened time.Time, channel string, alert *discordgo.Message) error {
	if alert == nil || !validID(alert.ID) || alert.ID == c.ID || !validID(channel) || alert.ChannelID != channel ||
		(alert.GuildID != "" && alert.GuildID != c.GuildID) || (alert.Author != nil && !alert.Author.Bot) {
		return errors.New("Discord no devolvió una alerta válida")
	}
	var stale bool
	err := cs.transact(c.GuildID, func(all map[string]Case) (bool, error) {
		current := all[c.ID]
		if !current.ReferenceMatch || current.Status != "pending" || !current.CreatedAt.Equal(opened) {
			stale = true
			return false, nil
		}
		current.AlertChannelID, current.AlertID = channel, alert.ID
		all[c.ID] = current
		return true, nil
	})
	if err == nil && stale {
		// The case was closed or replaced while Discord was sending the alert.
		c.AlertChannelID, c.AlertID = channel, alert.ID
		if !c.RemoveAlert(s) {
			return errors.New("no se pudo retirar el aviso anterior")
		}
	}
	return err
}

// The bot can also delete other people's messages. Verify the author and case first.
func (c Case) RemoveAlert(s BotSession) bool {
	reader, ok := s.(interface {
		ChannelMessage(string, string, ...discordgo.RequestOption) (*discordgo.Message, error)
		User(string, ...discordgo.RequestOption) (*discordgo.User, error)
	})
	if !ok || !c.ReferenceMatch || !validID(c.AlertChannelID) || !validID(c.AlertID) || c.AlertID == c.ID {
		return false
	}
	msg, err := reader.ChannelMessage(c.AlertChannelID, c.AlertID)
	if err != nil || msg == nil || msg.ID != c.AlertID || msg.ChannelID != c.AlertChannelID || (msg.GuildID != "" && msg.GuildID != c.GuildID) {
		return false
	}
	bot, err := reader.User("@me")
	if err != nil || bot == nil || bot.ID == "" || msg.Author == nil || msg.Author.ID != bot.ID || len(msg.Components) != 1 {
		return false
	}
	row, ok := msg.Components[0].(*discordgo.ActionsRow)
	if !ok || len(row.Components) != 1 {
		return false
	}
	button, ok := row.Components[0].(*discordgo.Button)
	if !ok || button.CustomID != "case:view:"+c.ID {
		return false
	}
	return s.ChannelMessageDelete(c.AlertChannelID, c.AlertID) == nil
}

func (m *Manager) GetCase(guild, id string) (Case, error) { return m.cases.Get(guild, id) }
func (m *Manager) ListCases(guild, user string, pending bool) ([]Case, error) {
	return m.cases.List(guild, user, pending)
}
func (m *Manager) DiscardCase(guild, id, reviewer string) error {
	return m.cases.transition(guild, id, "pending", "discarded", reviewer, ActionResult{Summary: "Descartado"})
}

func (c Case) Revision() string { return c.EditedAt.UTC().Format(time.RFC3339Nano) }

// Return the alert for this revision only after the close has been saved.
func (m *Manager) CloseReferenceCase(guild, id, reviewer, revision string) (Case, error) {
	var closed Case
	err := m.cases.transact(guild, func(all map[string]Case) (bool, error) {
		c := all[id]
		if c.ID != id || c.GuildID != guild || !c.ReferenceMatch || !c.ReviewOnly || c.Status != "pending" || c.Revision() != revision {
			return false, errors.New("el caso cambió o ya se cerró")
		}
		c.Status, c.Reviewer, c.UpdatedAt = "closed", reviewer, time.Now().UTC()
		if !c.deletionFailed() {
			c.Result = "Cerrado sin sanción."
		}
		all[id] = c
		closed = c
		return true, nil
	})
	if err != nil {
		return Case{}, err
	}
	return closed.copy(), nil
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
