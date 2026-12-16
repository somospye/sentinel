package automod

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

type OperationStatus string

const (
	Applied     OperationStatus = "applied"
	Rejected    OperationStatus = "rejected"
	Unconfirmed OperationStatus = "unconfirmed"
	Skipped     OperationStatus = "skipped"
)

type MessageActions struct {
	Deletion     OperationStatus `json:"deletion,omitempty"`
	Timeout      OperationStatus `json:"timeout,omitempty"`
	TimeoutUntil *time.Time      `json:"timeout_until,omitempty"`
}

type ActionResult struct {
	storeFailed bool
	MessageActions
	Kick    OperationStatus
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

// actionNotice keeps message content out of the embed. Optional evidence is
// an already cropped (and, for NSFW, pixelated) JPEG for the staff channel.
func (m *Manager) actionNotice(s BotSession, msg *discordgo.Message, reason string, result *ActionResult, evidence []byte) {
	err := m.cases.transition(msg.GuildID, msg.ID, "executing", "closed", "", *result)
	if err != nil {
		result.storeFailed = true
		fmt.Printf("Error guardando resultado: %v\n", err)
		result.Summary += " · Resultado sin guardar; comprueba Discord antes de intervenir."
	}
	channel := m.GetLogChannel(msg.GuildID)
	if channel == "" {
		return
	}
	embed := &discordgo.MessageEmbed{
		Title: "🚨 Automod", Description: fmt.Sprintf("%s · **%s**\nMiembro: `%s`", result.Summary, reason, msg.Author.ID),
		Color: 0xff0000, Timestamp: time.Now().Format(time.RFC3339), Footer: &discordgo.MessageEmbedFooter{Text: "Sentinel Automod"},
	}
	data := &discordgo.MessageSend{Embeds: []*discordgo.MessageEmbed{embed}}
	if len(evidence) > 0 {
		embed.Image = &discordgo.MessageEmbedImage{URL: "attachment://evidence.jpg"}
		data.Files = []*discordgo.File{{Name: "evidence.jpg", ContentType: "image/jpeg", Reader: bytes.NewReader(evidence)}}
	}
	if !result.storeFailed {
		data.Components = []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.Button{Label: "Ver caso", Style: discordgo.SecondaryButton, CustomID: "case:view:" + msg.ID}}}}
	}
	if _, err := s.ChannelMessageSendComplex(channel, data); err != nil {
		var rest *discordgo.RESTError
		if len(evidence) > 0 && errors.As(err, &rest) && rest.Response != nil && (rest.Response.StatusCode == 400 || rest.Response.StatusCode == 403) {
			// A log channel without Attach Files must still receive the notice.
			embed.Image = nil
			data.Files = nil
			if _, retryErr := s.ChannelMessageSendComplex(channel, data); retryErr == nil {
				return
			} else {
				err = retryErr
			}
		}
		fmt.Printf("Error enviando aviso de automod: %v\n", err)
	}
}

// Discord may have received the request even if its response never arrived.
func operationStatus(err error) OperationStatus {
	if err == nil {
		return Applied
	}
	var rest *discordgo.RESTError
	var network net.Error
	if errors.As(err, &network) || (errors.As(err, &rest) && rest.Response != nil && rest.Response.StatusCode >= 500) {
		return Unconfirmed
	}
	return Rejected
}

func (a MessageActions) summary() string {
	text := "Mensaje eliminado"
	switch a.Deletion {
	case Rejected:
		text = "Mensaje no eliminado"
	case Unconfirmed:
		text = "Borrado no confirmado"
	}
	switch a.Timeout {
	case Applied:
		return text + fmt.Sprintf(" · Aislamiento aplicado hasta <t:%d:f>", a.TimeoutUntil.Unix())
	case Rejected:
		return text + " · Aislamiento no aplicado. Revisa mis permisos y la jerarquía de roles."
	case Unconfirmed:
		return text + " · Aislamiento no confirmado. Comprueba el miembro en Discord antes de repetir la acción."
	}
	return text
}

func firstEvidence(evidence [][]byte) []byte {
	if len(evidence) > 0 {
		return evidence[0]
	}
	return nil
}

func (m *Manager) TakeAction(s BotSession, msg *discordgo.Message, reason string, muteDuration time.Duration, evidence ...[]byte) ActionResult {
	if err := m.startAction(s, msg, reason); err != nil {
		return ActionResult{Summary: "Acción no iniciada", storeFailed: !errors.Is(err, errDuplicateCase)}
	}
	var result ActionResult
	result.Deletion = operationStatus(s.ChannelMessageDelete(msg.ChannelID, msg.ID))
	result.Timeout = Skipped
	if muteDuration > 0 {
		until := time.Now().UTC().Add(muteDuration)
		result.Timeout = operationStatus(s.GuildMemberTimeout(msg.GuildID, msg.Author.ID, &until))
		if result.Timeout == Applied {
			result.TimeoutUntil = &until
		}
	}
	result.Summary = result.MessageActions.summary()
	m.actionNotice(s, msg, reason, &result, firstEvidence(evidence))
	return result
}

func (m *Manager) KickAndPurge(s BotSession, msg *discordgo.Message, reason string, evidence ...[]byte) ActionResult {
	if err := m.startAction(s, msg, reason); err != nil {
		return ActionResult{Summary: "Acción no iniciada", storeFailed: !errors.Is(err, errDuplicateCase)}
	}
	var result ActionResult
	result.Deletion = operationStatus(s.ChannelMessageDelete(msg.ChannelID, msg.ID))
	result.Timeout = Skipped
	parts := []string{result.MessageActions.summary()}
	result.Kick = operationStatus(s.GuildMemberDelete(msg.GuildID, msg.Author.ID))
	switch result.Kick {
	case Rejected:
		parts = append(parts, "Expulsión no aplicada", "Purga no intentada")
	case Unconfirmed:
		parts = append(parts, "Expulsión no confirmada", "Purga no intentada")
	case Applied:
		purge := purgeRecentMessages(s, msg.GuildID, msg.Author.ID)
		result.Purge = &purge
		parts = append(parts, "Expulsión aplicada", purge.Summary())
	}
	result.Summary = strings.Join(parts, " · ")
	m.actionNotice(s, msg, reason, &result, firstEvidence(evidence))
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
