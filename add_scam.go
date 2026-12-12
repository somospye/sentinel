package main

import (
	"fmt"
	"os"
	"slices"

	"github.com/bwmarrin/discordgo"
	"sentinel/internal/automod"
)

func addScam(s *discordgo.Session, i *discordgo.InteractionCreate, m *automod.Manager) {
	respond := func(text string) {
		_ = s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseChannelMessageWithSource, Data: &discordgo.InteractionResponseData{Content: text, Flags: discordgo.MessageFlagsEphemeral}})
	}
	if i.GuildID == "" || i.Member == nil || !(i.Member.Permissions&discordgo.PermissionBanMembers != 0 || (os.Getenv("ADMIN_ID") != "" && slices.Contains(i.Member.Roles, os.Getenv("ADMIN_ID"))) || (os.Getenv("MOD_ID") != "" && slices.Contains(i.Member.Roles, os.Getenv("MOD_ID")))) {
		respond("No tienes permiso para agregar imágenes de scam.")
		return
	}
	data := i.ApplicationCommandData()
	if len(data.Options) != 1 || data.Resolved == nil {
		respond("Falta la imagen.")
		return
	}
	id, ok := data.Options[0].Value.(string)
	if !ok {
		respond("Adjunto inválido.")
		return
	}
	att := data.Resolved.Attachments[id]
	if att == nil {
		respond("Adjunto inválido.")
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
