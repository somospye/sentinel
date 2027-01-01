package automod

import (
	"errors"
	"fmt"
	"net"
	"slices"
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
	Links   []string // not registered as a scam yet
	Removed int      // messages of a campaign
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

// evidence is what a notice shows besides the result. Pictures are reduced
// JPEGs, blurred if they are NSFW; spoiler hides them until staff open them.
type evidence struct {
	images  [][]byte
	spoiler bool
	notes   []string
	unsaved bool // not in the scam list: staff can add it from the notice
}

// actionNotice keeps the message text out of the card.
func (m *Manager) actionNotice(s BotSession, msg *discordgo.Message, reason string, result *ActionResult, shown evidence) {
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
	detail, small := result.Summary, slices.Clone(shown.notes)
	if result.Purge != nil {
		detail = strings.Replace(detail, " · "+result.Purge.Summary(), "", 1)
		small = append(small, result.Purge.notice())
	}
	small = append(small, "Miembro `"+msg.Author.ID+"`")
	card := Card{Color: ColorDanger, Icon: result.icon(), Title: reason, Body: "<@" + msg.Author.ID + "> · " + detail, Small: strings.Join(small, "\n"), Images: shown.images, Spoiler: shown.spoiler}
	if reason == ScamImageReason {
		card.Icon = "scam"
	}
	if !result.storeFailed {
		if shown.unsaved {
			card.Buttons = scamButtons(msg.ID)
		}
		card.Buttons = append(card.Buttons, caseButton(msg.ID, discordgo.SecondaryButton))
	}
	if result.Deletion != Applied {
		card.Buttons = append(card.Buttons, JumpButton(msg.GuildID, msg.ChannelID, msg.ID))
	}
	if _, err := s.ChannelMessageSendComplex(channel, card.Message()); err != nil {
		var rest *discordgo.RESTError
		if len(card.Images) > 0 && errors.As(err, &rest) && rest.Response != nil && slices.Contains([]int{400, 403, 413}, rest.Response.StatusCode) {
			// A log channel without Attach Files must still receive the notice.
			card.Images = nil
			if _, err = s.ChannelMessageSendComplex(channel, card.Message()); err == nil {
				return
			}
		}
		fmt.Printf("Error enviando aviso de automod: %v\n", err)
	}
}

func (r ActionResult) icon() string {
	switch {
	case r.Kick == Applied:
		return "kick"
	case r.Timeout == Applied:
		return "mute"
	case r.Deletion == Applied:
		return "trash"
	}
	return "warn"
}

// Discord may have received the request even if its response never arrived.
func operationStatus(err error) OperationStatus {
	if err == nil {
		return Applied
	}
	var rest *discordgo.RESTError
	var network net.Error
	if errors.As(err, &rest) && rest.Message != nil && rest.Message.Code == discordgo.ErrCodeUnknownMessage {
		return Applied // the message is already gone
	}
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
	return text + a.timeoutSummary()
}

func (a MessageActions) timeoutSummary() string {
	switch a.Timeout {
	case Applied:
		return fmt.Sprintf(" · Aislamiento aplicado hasta <t:%d:f>", a.TimeoutUntil.Unix())
	case Rejected:
		return " · Aislamiento no aplicado. Revisa mis permisos y la jerarquía de roles."
	case Unconfirmed:
		return " · Aislamiento no confirmado. Comprueba el miembro en Discord antes de repetir la acción."
	}
	return ""
}

func (m *Manager) TakeAction(s BotSession, msg *discordgo.Message, reason string, muteDuration time.Duration, pictures ...[]byte) ActionResult {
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
	m.actionNotice(s, msg, reason, &result, evidence{images: pictures, spoiler: true})
	return result
}

func (m *Manager) KickAndPurge(s BotSession, msg *discordgo.Message, reason string, pictures ...[]byte) ActionResult {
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
	m.actionNotice(s, msg, reason, &result, evidence{images: pictures})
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

// notice is short when everything went well; the case keeps the full figures.
func (p PurgeResult) notice() string {
	if p.ChannelListUnavailable || p.ChannelsUnchecked > 0 || p.DeletesUnconfirmed > 0 {
		return p.Summary()
	}
	return fmt.Sprintf("Purga completada: %d mensajes del miembro borrados tras revisar %d canales", p.DeletesConfirmed, p.ChannelsExamined)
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
