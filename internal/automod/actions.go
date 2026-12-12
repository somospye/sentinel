package automod

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

// actionNotice deliberately excludes message content, detector details and images.
func (m *Manager) actionNotice(s BotSession, msg *discordgo.Message, reason, result string) {
	id := m.actionCase(msg.GuildID, msg.ID, msg.Author.ID, reason, result)
	channel := m.GetLogChannel(msg.GuildID)
	if channel == "" {
		return
	}
	data := &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{{
		Title: "🚨 Automod", Description: fmt.Sprintf("%s · **%s**\nMiembro: `%s`", result, reason, msg.Author.ID),
		Color: 0xff0000, Timestamp: time.Now().Format(time.RFC3339), Footer: &discordgo.MessageEmbedFooter{Text: "Sentinel Automod"},
	}}}
	if id != "" {
		data.Components = []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.Button{Label: "Ver caso", Style: discordgo.SecondaryButton, CustomID: "case:view:" + id}}}}
	}
	if _, err := s.ChannelMessageSendComplex(channel, data); err != nil {
		fmt.Printf("Error enviando aviso de automod: %v\n", err)
	}
}

// Discord may have received the request even if its response never arrived.
func actionFailure(err error, rejected, uncertain string) string {
	var rest *discordgo.RESTError
	var network net.Error
	if errors.As(err, &network) || (errors.As(err, &rest) && rest.Response != nil && rest.Response.StatusCode >= 500) {
		return uncertain
	}
	return rejected
}

func (m *Manager) TakeAction(s BotSession, msg *discordgo.Message, reason, detail string, muteDuration time.Duration, cropData []byte) string {
	if !m.startAction(msg, reason) {
		return "Acción no iniciada"
	}
	result := "Mensaje eliminado"
	if err := s.ChannelMessageDelete(msg.ChannelID, msg.ID); err != nil {
		result = actionFailure(err, "Mensaje no eliminado", "Borrado no confirmado")
	}
	if muteDuration > 0 {
		until := time.Now().Add(muteDuration)
		if err := s.GuildMemberTimeout(msg.GuildID, msg.Author.ID, &until); err != nil {
			result += " · " + actionFailure(err, "Aislamiento no aplicado. Revisa mis permisos y la jerarquía de roles.", "Aislamiento no confirmado. Comprueba el miembro en Discord antes de repetir la acción.")
		} else {
			result += fmt.Sprintf(" · Aislamiento aplicado hasta <t:%d:f>", until.Unix())
		}
	}
	m.actionNotice(s, msg, reason, result)
	return result
}

func (m *Manager) KickAndPurge(s BotSession, msg *discordgo.Message, reason, detail string, cropData []byte) string {
	if !m.startAction(msg, reason) {
		return "Acción no iniciada"
	}
	parts := []string{"Mensaje eliminado"}
	if err := s.ChannelMessageDelete(msg.ChannelID, msg.ID); err != nil {
		parts[0] = actionFailure(err, "Mensaje no eliminado", "Borrado no confirmado")
	}
	if err := s.GuildMemberDelete(msg.GuildID, msg.Author.ID); err != nil {
		parts = append(parts, actionFailure(err, "Expulsión no aplicada", "Expulsión no confirmada"), "Purga no intentada")
	} else {
		parts = append(parts, "Expulsión aplicada")
		failed, deleted := false, 0
		channels, err := s.GuildChannels(msg.GuildID)
		if err != nil {
			failed = true
		} else {
			for _, channel := range channels {
				if channel == nil || channel.Type != discordgo.ChannelTypeGuildText {
					continue
				}
				messages, err := s.ChannelMessages(channel.ID, 100, "", "", "")
				if err != nil {
					failed = true
					continue
				}
				var ids []string
				for _, item := range messages {
					if item != nil && item.Author != nil && item.Author.ID == msg.Author.ID {
						ids = append(ids, item.ID)
					}
				}
				for i := 0; i < len(ids); i += 100 {
					end := i + 100
					if end > len(ids) {
						end = len(ids)
					}
					batch := ids[i:end]
					if len(batch) > 1 && s.ChannelMessagesBulkDelete(channel.ID, batch) == nil {
						deleted += len(batch)
						continue
					}
					for _, id := range batch {
						if s.ChannelMessageDelete(channel.ID, id) != nil {
							failed = true
						} else {
							deleted++
						}
					}
				}
			}
		}
		if failed {
			parts = append(parts, fmt.Sprintf("Purga incompleta (%d mensajes eliminados)", deleted))
		} else {
			parts = append(parts, fmt.Sprintf("Purga completada (%d mensajes eliminados; hasta 100 por canal)", deleted))
		}
	}
	result := strings.Join(parts, " · ")
	m.actionNotice(s, msg, reason, result)
	return result
}
