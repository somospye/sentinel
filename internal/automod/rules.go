package automod

import (
	"crypto/sha256"
	"fmt"
	"github.com/bwmarrin/discordgo"

	"os"
	"slices"
	"time"
)

type textDecision struct {
	reason, detail string
	timeout        time.Duration
}

const ruleFailure = "ERROR · regla de texto no evaluada"

func (m *Manager) evaluateText(msg *discordgo.Message) textDecision {
	if msg.Content != "" {
		for _, r := range m.SpamFilters {
			if ok, err := r.Filter.MatchString(msg.Content); err != nil {
				return textDecision{reason: ruleFailure}
			} else if ok {
				var dur time.Duration
				if r.Mute {
					dur = 7 * 24 * time.Hour
				}
				return textDecision{"Spam Filter", r.WarnMessage, dur}
			}
		}
		for _, r := range m.ScamFilters {
			if ok, err := r.MatchString(msg.Content); err != nil {
				return textDecision{reason: ruleFailure}
			} else if ok {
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
		m.analyze(s, event.Message, false, false)
	}
}
func (m *Manager) AnalyzeMessageEdit(s BotSession, event *discordgo.MessageUpdate) {
	if event == nil || event.Message == nil {
		return
	}
	msg := *event.Message
	noPayload := msg.Content == "" && msg.Attachments == nil && msg.Mentions == nil
	if noPayload && msg.EditedTimestamp == nil {
		return // e.g. an embed-only update, not evidence of an edit
	}
	partial := msg.Author == nil || msg.Author.ID == ""
	if partial || noPayload {
		// A revision is enough to revoke authority, even if REST is slow or
		// cannot identify the author. Do not mark an unresolved event as seen:
		// a subsequent complete payload must still be analysed.
		if validID(msg.GuildID) && validID(msg.ID) {
			m.mu.Lock()
			delete(m.seen, "latest:"+msg.GuildID+":"+msg.ID)
			m.mu.Unlock()
			if m.cases != nil {
				if err := m.cases.invalidateConfirmation(&msg); err != nil {
					m.alert(s, &msg, "no se pudo actualizar la revisión de la edición")
				}
			}
		}
		if noPayload {
			return
		}
		// Recover identity only: never replay old content as a new edit.
		before := event.BeforeUpdate
		if before == nil || before.Author == nil || before.Author.ID == "" {
			if reader, ok := s.(interface {
				ChannelMessage(string, string, ...discordgo.RequestOption) (*discordgo.Message, error)
			}); ok && validID(msg.ChannelID) && validID(msg.ID) && validID(msg.GuildID) {
				fetched, err := reader.ChannelMessage(msg.ChannelID, msg.ID)
				if err == nil && fetched != nil {
					copyMsg := *fetched
					before = &copyMsg
					if before.GuildID == "" {
						if channels, ok := s.(interface {
							Channel(string, ...discordgo.RequestOption) (*discordgo.Channel, error)
						}); ok {
							if channel, e := channels.Channel(msg.ChannelID); e == nil && channel != nil && channel.ID == msg.ChannelID {
								before.GuildID = channel.GuildID
							}
						}
					}
				}
			}
		}
		if before == nil || before.Author == nil || before.Author.ID == "" || before.ID != msg.ID || before.ChannelID != msg.ChannelID || before.GuildID != msg.GuildID {
			if msg.GuildID != "" {
				m.alert(s, &msg, "edición parcial sin identidad verificable")
			}
			return
		}
		msg.Author = before.Author
		if msg.Member == nil {
			msg.Member = before.Member
		}
	}
	m.analyze(s, &msg, true, partial)
}
func (m *Manager) analyze(s BotSession, msg *discordgo.Message, edit, partial bool) {
	if msg == nil || msg.Author == nil || msg.Author.Bot || msg.GuildID == "" || (msg.Member != nil && slices.Contains(msg.Member.Roles, os.Getenv("ADMIN_ID"))) {
		return
	}
	if edit && msg.Content == "" && msg.Attachments == nil && msg.Mentions == nil {
		return
	}
	messageKey := msg.GuildID + ":" + msg.ID
	key := messageKey
	if edit {
		h := sha256.New()
		fmt.Fprintf(h, "%v:%s", msg.EditedTimestamp, msg.Content)
		for _, a := range msg.Attachments {
			if a != nil {
				fmt.Fprintf(h, ":%s:%s:%s:%s", a.ID, a.Filename, a.ContentType, a.URL)
			}
		}
		for _, u := range msg.Mentions {
			if u != nil {
				fmt.Fprintf(h, ":@%s", u.ID)
			}
		}
		key += fmt.Sprintf(":%x", h.Sum(nil))
	}
	now := time.Now()
	if !m.acceptEvent(messageKey, key, now) {
		return
	}
	if edit && m.cases != nil {
		if err := m.cases.invalidateConfirmation(msg); err != nil {
			m.alert(s, msg, "no se pudo actualizar la revisión de la edición")
			partial = true
		}
	}
	// Count a post once, but check every accepted revision and every image.
	var last time.Time
	d := m.evaluateText(msg)
	risk := m.textRisk(msg, now)
	cfg := m.ConfigFor(msg.GuildID)
	reason := "Posible estafa · texto"
	failure := ""
	if d.reason == ruleFailure || risk == riskUnavailable {
		failure = ruleFailure
	}
	if cfg.SemanticDetection {
		if hit, failed := m.semanticReview(msg.GuildID, msg.Content); failed {
			failure = semanticFailure
		} else if hit {
			reason = "Posible estafa · texto (semántica)"
			risk = reviewThreshold
		}
	}
	incomplete := failure != ""
	if incomplete {
		m.alert(s, msg, failure)
		partial = true
		risk = reviewThreshold
	}
	if partial && d.reason != "" {
		d = textDecision{}
		risk = reviewThreshold
	}
	if d.reason == "" && !edit && !incomplete {
		if m.isSpamming(msg.GuildID, msg.Author.ID, msg.Content, now) {
			d = textDecision{"Spam", "Enviando mensajes demasiado rápido.", 5 * time.Minute}
		} else {
			m.mu.Lock()
			actor := msg.GuildID + ":" + msg.Author.ID
			last = m.LastActivity[actor]
			m.LastActivity[actor] = now
			m.activityDirty = true
			m.mu.Unlock()
		}
	}
	m.recordText(msg.GuildID, edit, d.reason != "" || risk >= reviewThreshold)
	if d.reason != "" {
		m.TakeAction(s, msg, d.reason, d.detail, d.timeout, nil)
	}
	if countImageAttachments(msg.Attachments) > 0 {
		m.analyzeImages(s, msg, imagePolicy{cfg: cfg, risk: risk, acted: d.reason != "", textFailure: failure, revision: now.Add(5 * time.Minute), legacy: !partial && legacyImageAction(msg, edit, last, now)})
	} else if incomplete {
		m.review(nil, msg, failure, true)
	} else if d.reason == "" && risk >= reviewThreshold {
		m.review(s, msg, reason, true)
	}
}
func (m *Manager) acceptEvent(messageKey, key string, now time.Time) bool {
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
	m.seen["latest:"+messageKey] = m.seen[key]
	return true
}
