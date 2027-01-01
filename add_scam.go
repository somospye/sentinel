package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"

	"github.com/bwmarrin/discordgo"
	"sentinel/internal/automod"
)

func canAddScam(member *discordgo.Member) bool {
	if member == nil {
		return false
	}
	has := func(variable string) bool {
		role := os.Getenv(variable)
		return role != "" && slices.Contains(member.Roles, role)
	}
	return member.Permissions&discordgo.PermissionBanMembers != 0 || has("ADMIN_ID") || has("MOD_ID")
}

func addScam(s *discordgo.Session, i *discordgo.InteractionCreate, m *automod.Manager) {
	if i.GuildID == "" || !canAddScam(i.Member) {
		privateReply(s, i, "No tienes permiso para agregar imágenes de scam.")
		return
	}
	data := i.ApplicationCommandData()
	if len(data.Options) != 1 || data.Resolved == nil {
		privateReply(s, i, "Falta la imagen.")
		return
	}
	id, ok := data.Options[0].Value.(string)
	if !ok {
		privateReply(s, i, "Adjunto inválido.")
		return
	}
	att := data.Resolved.Attachments[id]
	if att == nil {
		privateReply(s, i, "Adjunto inválido.")
		return
	}
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredChannelMessageWithSource, Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral}}); err != nil {
		return
	}
	name, err := m.AddScamReference(i.GuildID, att.URL)
	content := fmt.Sprintf("Imagen agregada como `%s`.", name)
	if err != nil {
		content = "No se pudo activar la referencia. Comprueba el formato y tamaño de la imagen, el detector y el almacenamiento."
	}
	_, _ = s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &content})
}

// decideScam answers «Guardar como estafa» and «No es estafa» in the notice of
// a campaign. The sanction was already applied and does not change.
func decideScam(s *discordgo.Session, i *discordgo.InteractionCreate, m *automod.Manager) {
	if !canAddScam(i.Member) || i.Message == nil {
		privateReply(s, i, "No tienes permiso para cambiar la lista de estafas.")
		return
	}
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredChannelMessageWithSource, Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral}}); err != nil {
		log.Printf("Acuse de la decisión: %v", err)
		return
	}
	actor := i.Member.User.ID
	action, id, _ := strings.Cut(strings.TrimPrefix(i.MessageComponentData().CustomID, "scam:"), ":")
	var reply, decision string
	var err error
	switch action {
	case "save":
		decision = "Guardado como estafa por <@" + actor + ">"
		reply, err = m.SaveScam(i.GuildID, id, actor, automod.NoticePictures(i.Message.Components))
	case "clear":
		decision = "Marcado como «no es estafa» por <@" + actor + ">"
		reply = "Anotado, no se guarda nada. La sanción sigue activa: si fue un error, quita el aislamiento desde el perfil del miembro."
		err = m.NotScam(i.GuildID, id, actor)
	default:
		caseReply(s, i, "Acción desconocida.", nil)
		return
	}
	if errors.Is(err, automod.ErrDecided) {
		caseReply(s, i, "Este caso ya estaba decidido. Pulsa **Ver caso** para ver quién lo hizo.", nil)
		return
	}
	if err != nil {
		log.Printf("Decisión del caso %s: %v", id, err)
		caseReply(s, i, "No se pudo guardar la decisión. Comprueba el detector y el almacenamiento, o añade la imagen con `/add-scam`.", nil)
		return
	}
	caseReply(s, i, reply, nil)
	parts := automod.DecidedNotice(i.Message.Components, decision)
	if parts == nil {
		return
	}
	edit := &discordgo.MessageEdit{ID: i.Message.ID, Channel: i.Message.ChannelID, Components: &parts, Flags: discordgo.MessageFlagsIsComponentsV2, AllowedMentions: &discordgo.MessageAllowedMentions{}}
	if _, err := s.ChannelMessageEditComplex(edit); err != nil {
		// The decision is saved: the buttons will only answer that it is done.
		log.Printf("Aviso sin actualizar: %v", err)
	}
}
