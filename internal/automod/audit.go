package automod

import (
	"fmt"
	"time"

	"github.com/bwmarrin/discordgo"
)

// MatchAuditEntry refuses ambiguous or stale attribution, including entries
// with an absent action or malformed snowflake. Event time is captured before fetching.
func MatchAuditEntry(entries []*discordgo.AuditLogEntry, action discordgo.AuditLogAction, target string, at time.Time) *discordgo.AuditLogEntry {
	if target == "" {
		return nil
	}
	var match *discordgo.AuditLogEntry
	for _, entry := range entries {
		if entry == nil || entry.ActionType == nil || *entry.ActionType != action || entry.TargetID != target || entry.UserID == "" {
			continue
		}
		created, err := discordgo.SnowflakeTimestamp(entry.ID)
		if err != nil || created.Before(at.Add(-15*time.Second)) || created.After(at.Add(5*time.Second)) {
			continue
		}
		if match != nil {
			return nil
		}
		match = entry
	}
	return match
}

func (m *Manager) FindAuditEntry(s *discordgo.Session, guildID string, action discordgo.AuditLogAction, target string, at time.Time) *discordgo.AuditLogEntry {
	if guildID == "" || target == "" {
		return nil
	}
	log, err := s.GuildAuditLog(guildID, "", "", int(action), 50)
	if err != nil || log == nil {
		return nil
	}
	return MatchAuditEntry(log.AuditLogEntries, action, target, at)
}

// The legacy API cannot identify the target, so it must not claim attribution.
func (m *Manager) GetLatestAuditLogExecutor(s *discordgo.Session, guildID string, action discordgo.AuditLogAction) string {
	return "Desconocido"
}

func (m *Manager) LogEventWithAudit(s *discordgo.Session, guildID string, action discordgo.AuditLogAction, embed *discordgo.MessageEmbed) {
	embed.Description = "Responsable: Desconocido\n" + embed.Description
	m.LogEvent(s, guildID, embed)
}

func (m *Manager) LogEventWithTargetAudit(s *discordgo.Session, guildID string, action discordgo.AuditLogAction, target string, embed *discordgo.MessageEmbed) {
	entry := m.FindAuditEntry(s, guildID, action, target, time.Now())
	attribution := "Responsable no confirmado"
	if entry != nil {
		attribution = fmt.Sprintf("Responsable: <@%s>", entry.UserID)
	}
	embed.Description = attribution + "\n" + embed.Description
	m.LogEvent(s, guildID, embed)
}
