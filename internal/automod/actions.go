package automod

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

type ActionResult struct {
	Summary string
	Purge   *PurgeResult
}

type PurgeResult struct {
	ChannelListUnavailable bool `json:"channel_list_unavailable,omitempty"`
	ChannelsExamined       int  `json:"channels_examined"`
	ChannelsUnchecked      int  `json:"channels_unchecked"`
	MessagesExamined       int  `json:"messages_examined"`
	MemberMessages         int  `json:"member_messages"`
	DeletesConfirmed       int  `json:"deletes_confirmed"`
	DeletesUnconfirmed     int  `json:"deletes_unconfirmed"`
}

// actionNotice deliberately excludes message content, detector details and images.
func (m *Manager) actionNotice(s BotSession, msg *discordgo.Message, reason string, result ActionResult) {
	id := m.actionCase(msg.GuildID, msg.ID, result)
	channel := m.GetLogChannel(msg.GuildID)
	if channel == "" {
		return
	}
	data := &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{{
		Title: "🚨 Automod", Description: fmt.Sprintf("%s · **%s**\nMiembro: `%s`", result.Summary, reason, msg.Author.ID),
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
	m.actionNotice(s, msg, reason, ActionResult{Summary: result})
	return result
}

func (m *Manager) KickAndPurge(s BotSession, msg *discordgo.Message, reason, detail string, cropData []byte) ActionResult {
	if !m.startAction(msg, reason) {
		return ActionResult{Summary: "Acción no iniciada"}
	}
	parts := []string{"Mensaje eliminado"}
	if err := s.ChannelMessageDelete(msg.ChannelID, msg.ID); err != nil {
		parts[0] = actionFailure(err, "Mensaje no eliminado", "Borrado no confirmado")
	}
	var result ActionResult
	if err := s.GuildMemberDelete(msg.GuildID, msg.Author.ID); err != nil {
		parts = append(parts, actionFailure(err, "Expulsión no aplicada", "Expulsión no confirmada"), "Purga no intentada")
	} else {
		purge := purgeRecentMessages(s, msg.GuildID, msg.Author.ID)
		result.Purge = &purge
		parts = append(parts, "Expulsión aplicada", purge.Summary())
	}
	result.Summary = strings.Join(parts, " · ")
	m.actionNotice(s, msg, reason, result)
	return result
}

const purgeReadLimit = 100

func purgeRecentMessages(s BotSession, guildID, userID string) PurgeResult {
	channels, err := s.GuildChannels(guildID)
	if err != nil {
		return PurgeResult{ChannelListUnavailable: true}
	}
	var p PurgeResult
	for _, channel := range channels {
		if channel == nil || channel.Type != discordgo.ChannelTypeGuildText {
			continue
		}
		messages, err := s.ChannelMessages(channel.ID, purgeReadLimit, "", "", "")
		if err != nil {
			p.ChannelsUnchecked++
			continue
		}
		p.ChannelsExamined++
		p.MessagesExamined += len(messages)
		var ids []string
		for _, item := range messages {
			if item != nil && item.Author != nil && item.Author.ID == userID {
				ids = append(ids, item.ID)
			}
		}
		p.MemberMessages += len(ids)
		if len(ids) > 1 && s.ChannelMessagesBulkDelete(channel.ID, ids) == nil {
			p.DeletesConfirmed += len(ids)
			continue
		}
		for _, id := range ids {
			if s.ChannelMessageDelete(channel.ID, id) == nil {
				p.DeletesConfirmed++
			} else {
				p.DeletesUnconfirmed++
			}
		}
	}
	return p
}

func (p PurgeResult) Summary() string {
	if p.ChannelListUnavailable {
		return "Purga incompleta. No se pudo obtener la lista de canales; no se examinó ninguno."
	}
	status := "Purga completada"
	if p.ChannelsUnchecked > 0 || p.DeletesUnconfirmed > 0 {
		status = "Purga incompleta"
	}
	return fmt.Sprintf("%s. Canales de texto examinados: %d; sin comprobar: %d. Mensajes examinados: %d (hasta %d por canal); del miembro: %d. Borrados confirmados: %d; sin confirmar: %d.", status, p.ChannelsExamined, p.ChannelsUnchecked, p.MessagesExamined, purgeReadLimit, p.MemberMessages, p.DeletesConfirmed, p.DeletesUnconfirmed)
}
