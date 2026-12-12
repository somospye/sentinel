package automod

import (
	"crypto/sha256"
	"fmt"
	"github.com/bwmarrin/discordgo"
	"github.com/dlclark/regexp2"
	"log"
	"os"
	"slices"
	"time"
)

type textDecision struct {
	reason, detail string
	timeout        time.Duration
}

func matches(re *regexp2.Regexp, text string) bool {
	ok, err := re.MatchString(text)
	if err != nil {
		log.Print("Regla no evaluada: se agotó el tiempo")
		return false
	}
	return ok
}
func (m *Manager) evaluateText(msg *discordgo.Message) textDecision {
	if msg.Content != "" {
		for _, r := range m.SpamFilters {
			if matches(r.Filter, msg.Content) {
				var dur time.Duration
				if r.Mute {
					dur = 7 * 24 * time.Hour
				}
				return textDecision{"Spam Filter", r.WarnMessage, dur}
			}
		}
		for _, r := range m.ScamFilters {
			if matches(r, msg.Content) {
				return textDecision{"Scam Phrase Filter", "Posible estafa en el texto.", 0}
			}
		}
	}
	if len(msg.Mentions) > 5 {
		return textDecision{"Mass Mention", "Demasiadas menciones en un solo mensaje.", 7 * 24 * time.Hour}
	}
	return textDecision{}
}
func (m *Manager) AnalyzeMessage(s BotSession, event *discordgo.MessageCreate) {
	if event != nil {
		m.analyze(s, event.Message, false)
	}
}
func (m *Manager) AnalyzeMessageEdit(s BotSession, event *discordgo.MessageUpdate) {
	if event != nil {
		m.analyze(s, event.Message, true)
	}
}
func (m *Manager) analyze(s BotSession, msg *discordgo.Message, edit bool) {
	if msg == nil || msg.Author == nil || msg.Author.Bot || msg.GuildID == "" || (msg.Member != nil && slices.Contains(msg.Member.Roles, os.Getenv("ADMIN_ID"))) {
		return
	}
	if edit && msg.Content == "" && msg.Attachments == nil && msg.Mentions == nil {
		return
	}
	key := msg.GuildID + ":" + msg.ID
	if edit {
		h := sha256.New()
		fmt.Fprintf(h, "%v:%s", msg.EditedTimestamp, msg.Content)
		for _, a := range msg.Attachments {
			if a != nil {
				fmt.Fprintf(h, ":%s", a.ID)
			}
		}
		key += fmt.Sprintf(":%x", h.Sum(nil))
	}
	if !m.acceptEvent(key, time.Now()) {
		return
	}
	// Check content before frequency and attachments. An edit is not another post.
	d := m.evaluateText(msg)
	if d.reason != "" {
		m.TakeAction(s, msg, d.reason, d.detail, d.timeout, nil)
		return
	}
	if edit {
		if countImageAttachments(msg.Attachments) >= minEditedImageAttachments {
			m.analyzeImages(s, msg, msg.Attachments, "[Mensaje editado]")
		}
		return
	}
	if m.isSpamming(msg.GuildID, msg.Author.ID, msg.Content) {
		m.TakeAction(s, msg, "Spam", "Enviando mensajes demasiado rápido.", 5*time.Minute, nil)
		return
	}
	now := time.Now()
	actor := msg.GuildID + ":" + msg.Author.ID
	m.mu.Lock()
	last := m.LastActivity[actor]
	m.LastActivity[actor] = now
	m.activityDirty = true
	m.mu.Unlock()
	n := countImageAttachments(msg.Attachments)
	if n >= 2 || (n == 1 && (now.Sub(last) > 7*24*time.Hour || (msg.Member != nil && now.Sub(msg.Member.JoinedAt) < 7*24*time.Hour))) {
		m.analyzeImages(s, msg, msg.Attachments, "")
	}
}
func (m *Manager) acceptEvent(key string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seen == nil {
		m.seen = map[string]time.Time{}
	}
	if !now.Before(m.nextSweep) {
		for k, t := range m.seen {
			if !now.Before(t) {
				delete(m.seen, k)
			}
		}
		for k, h := range m.messageHistory {
			if len(h) == 0 || now.Sub(h[len(h)-1].Timestamp) > 5*time.Second {
				delete(m.messageHistory, k)
			}
		}
		for k, t := range m.LastActivity {
			if now.Sub(t) > 7*24*time.Hour {
				delete(m.LastActivity, k)
				m.activityDirty = true
			}
		}
		m.nextSweep = now.Add(time.Minute)
	}
	if now.Before(m.seen[key]) {
		return false
	}
	m.seen[key] = now.Add(5 * time.Minute)
	return true
}
