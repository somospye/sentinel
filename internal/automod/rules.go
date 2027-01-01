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
	reason  string
	timeout time.Duration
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
				return textDecision{"Spam Filter", dur}
			}
		}
		for _, r := range m.ScamFilters {
			if ok, err := r.MatchString(msg.Content); err != nil {
				return textDecision{reason: ruleFailure}
			} else if ok {
				return textDecision{"Scam Phrase Filter", 0}
			}
		}
	}
	if len(msg.Mentions) > 5 {
		return textDecision{"Mass Mention", 7 * 24 * time.Hour}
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
		if validID(msg.GuildID) && validID(msg.ID) && m.cases != nil {
			if _, err := m.cases.invalidateConfirmation(&msg); err != nil {
				m.alert(s, &msg, "no se pudo actualizar la revisión de la edición")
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
	msg, forwarded := withForwarded(msg)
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
				fmt.Fprintf(h, ":%s:%s:%s:%s:%d", a.ID, a.Filename, a.ContentType, a.URL, a.Flags)
			}
		}
		// The pictures of a link arrive later, without an edit by the member.
		for _, e := range msg.Embeds {
			if e != nil && e.Type == discordgo.EmbedTypeImage {
				fmt.Fprintf(h, ":!%s", e.URL)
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
	if edit && !partial && m.cases != nil {
		manual, err := m.cases.invalidateConfirmation(msg)
		partial = manual || err != nil
		if err != nil {
			m.alert(s, msg, "no se pudo actualizar la revisión de la edición")
		}
	}
	// An unverified edit never authorizes a sanction.
	act, cfg, load := !partial, m.ConfigFor(msg.GuildID), cargoOf(msg)
	seen := m.spread.note(msg, edit, act, now)
	if seen.joined != "" {
		m.removeCopy(s, msg, seen.joined)
		m.recordText(msg.GuildID, edit, true)
		return
	}
	if len(seen.campaign) > 0 {
		if m.stopCampaign(s, msg, seen, load, m.lookInSlot(msg.GuildID, cfg)) {
			m.recordText(msg.GuildID, edit, true)
			return
		}
		m.spread.release(msg)
	}
	// Whoever forwards a text did not write it, and may be reporting it.
	partial = partial || forwarded
	// Count a post once, but check every accepted revision and every image.
	d := m.evaluateText(msg)
	if d.reason != ruleFailure && m.hasScamLink(msg.GuildID, msg.Content) {
		d = textDecision{ScamLinkReason, campaignTimeout}
	}
	risk := m.textRisk(msg, now)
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
		reason = d.reason
		d = textDecision{}
		risk = reviewThreshold
	}
	if d.reason == "" && !edit && !incomplete {
		if m.isSpamming(msg.GuildID, msg.Author.ID, msg.Content, now) {
			d = textDecision{"Spam", 5 * time.Minute}
		}
	}
	if d.reason != "" || risk >= reviewThreshold {
		seen.review = ""
	}
	m.recordText(msg.GuildID, edit, d.reason != "" || risk >= reviewThreshold || seen.review != "")
	hasImages := len(load.pictures) > 0
	if d.reason != "" && !hasImages {
		m.TakeAction(s, msg, d.reason, d.timeout)
	}
	if hasImages {
		// Wait for the image scan before applying a text action. A reference
		// match must still kick and purge even if the message also tripped a
		// text rule; resolve decides which single action applies.
		m.analyzeImages(s, msg, imagePolicy{cfg: cfg, risk: risk, textDecision: d, textFailure: failure,
			bait: seen.bait, review: seen.review, flagged: discordLabel(cfg, msg.Attachments), forwarded: forwarded, act: act && !moderator(msg), load: load})
	} else if incomplete {
		if !m.review(nil, msg, failure, true) {
			m.alert(s, msg, "no se pudo guardar la revisión")
		}
	} else if d.reason == "" && risk >= reviewThreshold {
		m.review(s, msg, reason, true)
	} else if seen.bait && d.reason == "" {
		m.review(s, msg, baitReason, true)
	} else if seen.review != "" {
		m.review(s, msg, seen.review, true)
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
		m.nextSweep = now.Add(time.Minute)
	}
	if now.Before(m.seen[key]) {
		return false
	}
	m.seen[key] = now.Add(5 * time.Minute)
	return true
}
