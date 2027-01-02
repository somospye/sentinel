package automod

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
)

type counts struct{ requested, completed int }
type coverage struct {
	Messages, Edits, Flags, Images, Pending, Errors, Recovered int
	categories                                                 map[string]counts
	alerts                                                     map[string]time.Time
}
type monitoring struct {
	mu     sync.Mutex
	guilds map[string]*coverage
}

func (m *monitoring) update(guild string, fn func(*coverage)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.guilds == nil {
		m.guilds = map[string]*coverage{}
	}
	if m.guilds[guild] == nil {
		m.guilds[guild] = &coverage{categories: map[string]counts{}, alerts: map[string]time.Time{}}
	}
	fn(m.guilds[guild])
}
func (m *Manager) recordText(guild string, edit, flag bool) {
	m.monitor.update(guild, func(c *coverage) {
		if edit {
			c.Edits++
		} else {
			c.Messages++
		}
		if flag {
			c.Flags++
		}
	})
}
func (m *Manager) beginImages(guild string, cfg Config, n int) {
	m.monitor.update(guild, func(c *coverage) {
		c.Images += n
		c.Pending += n
		for name, on := range requested(cfg) {
			if on {
				x := c.categories[name]
				x.requested += n
				c.categories[name] = x
			}
		}
	})
}
func (m *Manager) endImage(guild string, cfg Config, r scan) {
	m.monitor.update(guild, func(c *coverage) {
		c.Pending--
		if r.failure != "" {
			c.Errors++
		}
		for name, on := range requested(cfg) {
			if on && r.complete[name] {
				x := c.categories[name]
				x.completed++
				c.categories[name] = x
			}
		}
	})
}
func (m *Manager) alert(s BotSession, msg *discordgo.Message, why string) {
	var send bool
	m.monitor.update(msg.GuildID, func(c *coverage) {
		now := time.Now()
		if !now.Before(c.alerts[why]) {
			send = true
			c.alerts[why] = now.Add(5 * time.Minute)
		}
	})
	if !send {
		return
	}
	detail := fmt.Sprintf("Aviso de moderación: %s (mensaje %s, canal %s)", why, msg.ID, msg.ChannelID)
	fmt.Println(detail)
	if channel := m.GetLogChannel(msg.GuildID); s != nil && channel != "" {
		card := Card{
			Color: ColorWarning, Icon: "warn", Title: "Aviso de moderación", Body: capitalized(why),
			Small:   fmt.Sprintf("<#%s> · mensaje `%s`", msg.ChannelID, msg.ID),
			Buttons: []discordgo.MessageComponent{JumpButton(msg.GuildID, msg.ChannelID, msg.ID)},
		}
		if cause, ok := strings.CutPrefix(why, imageUnseen); ok {
			card.Title, card.Body = "No pude ver una imagen", "Motivo: "+cause+". Por esto no hay sanción: ábrela y decide."
			card.Small += "\nSi es una estafa, guárdala con `/add-scam`. El caso queda en `/casos pendientes`."
		}
		if _, err := s.ChannelMessageSendComplex(channel, card.Message()); err != nil {
			fmt.Printf("Error enviando aviso de moderación: %v\n", err)
		}
	}
}

func (m *Manager) ModerationStatus(guild string) string {
	cfg := m.ConfigFor(guild)
	enabled := requested(cfg)
	enabled["semántica"] = cfg.SemanticDetection
	enabled[openAIName] = cfg.OpenAIDetection
	ready := map[string]bool{"scam": m.Scanner != nil, "sexual": m.NSFW != nil || (m.openAI != nil && cfg.OpenAIDetection), "gore": m.graphic != nil, "violencia": m.graphic != nil, "sensible": m.graphic != nil, "OCR": m.ocr != nil, "semántica": m.semantic != nil, openAIName: m.openAI != nil}
	if scanner, ok := m.Scanner.(*CLIPScanner); ok && scanner != nil {
		scanner.mu.RLock()
		ready["scam"] = scanner.referenceErr == nil && scanner.guildErrors[guild] == nil
		scanner.mu.RUnlock()
	}
	copies := "no disponible"
	if scanner, ok := m.Scanner.(*CLIPScanner); ok && scanner != nil && scanner.copies != nil {
		copies = "listo"
	}
	var out strings.Builder
	m.monitor.update(guild, func(c *coverage) {
		fmt.Fprintf(&out, "**Moderación · desde el arranque**\nPublicaciones: %d · ediciones: %d · alertas de texto: %d\nImágenes: %d · completas: %d · pendientes: %d · errores: %d · recuperadas para revisión: %d\n", c.Messages, c.Edits, c.Flags, c.Images, c.Images-c.Errors-c.Pending, c.Pending, c.Errors, c.Recovered)
		for _, name := range []string{"scam", "sexual", "gore", "violencia", "sensible", "OCR", "semántica", openAIName} {
			state := "listo"
			if !ready[name] {
				state = "no disponible"
			} else if name == openAIName && m.openAI.pausedAt(time.Now()) {
				state = "en pausa"
			}
			if !enabled[name] {
				state = "desactivado (" + state + ")"
			}
			x := c.categories[name]
			ratio := "sin solicitudes"
			if x.requested > 0 {
				ratio = fmt.Sprintf("%d/%d (%.1f%%)", x.completed, x.requested, 100*float64(x.completed)/float64(x.requested))
			}
			fmt.Fprintf(&out, "%s: %s · %s\n", name, state, ratio)
		}
	})
	fmt.Fprintf(&out, "Copias recortadas o con marco: %s\n", copies)
	m.mu.RLock()
	fmt.Fprintf(&out, "Dominios de riesgo locales: %d · enlaces de estafa de este servidor: %d\n", len(m.reputation), len(m.scamLinks[guild]))
	m.mu.RUnlock()
	if fp, fn, err := m.feedbackCounts(guild); err == nil {
		fmt.Fprintf(&out, "Reportes del equipo (90 días): %d falsos positivos · %d falsos negativos", fp, fn)
	} else {
		out.WriteString("Reportes no disponibles")
	}
	return out.String()
}
