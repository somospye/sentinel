package main

import (
	"log"
	"strconv"
	"strings"

	"github.com/bwmarrin/discordgo"
	"sentinel/internal/automod"
)

// showStats edits the deferred reply. discordgo's WebhookEdit has no flags,
// and Discord needs one to accept the new components in an edit.
func showStats(s *discordgo.Session, i *discordgo.InteractionCreate, m *automod.Manager, days int) {
	parts, err := m.StatsPanel(i.GuildID, days)
	if err != nil {
		log.Printf("Leer estadísticas: %v", err)
		parts = []discordgo.MessageComponent{discordgo.TextDisplay{Content: "No se pudieron leer los casos. Avisa a quien mantiene el bot."}}
	}
	editPanel(s, i, parts)
}

func editPanel(s *discordgo.Session, i *discordgo.InteractionCreate, parts []discordgo.MessageComponent) {
	data := struct {
		Components      []discordgo.MessageComponent      `json:"components"`
		Flags           discordgo.MessageFlags            `json:"flags"`
		AllowedMentions *discordgo.MessageAllowedMentions `json:"allowed_mentions"`
	}{parts, discordgo.MessageFlagsIsComponentsV2, &discordgo.MessageAllowedMentions{}}
	if _, err := s.RequestWithBucketID("PATCH", discordgo.EndpointWebhookMessage(i.AppID, i.Token, "@original"), data, discordgo.EndpointWebhookToken("", "")); err != nil {
		log.Printf("Panel de estadísticas: %v", err)
	}
}

func statsPeriod(opts []*discordgo.ApplicationCommandInteractionDataOption) int {
	for _, opt := range opts {
		if opt != nil && opt.Name == "periodo" {
			if days, ok := opt.Value.(float64); ok && automod.StatsDays(int(days)) {
				return int(days)
			}
		}
	}
	return 30
}

// changeStatsPeriod answers the buttons of the panel, which only its owner sees.
func changeStatsPeriod(s *discordgo.Session, i *discordgo.InteractionCreate, m *automod.Manager) {
	days, err := strconv.Atoi(strings.TrimPrefix(i.MessageComponentData().CustomID, "stats:"))
	if err != nil || !automod.StatsDays(days) {
		privateReply(s, i, "Periodo no válido. Vuelve a abrir `/moderacion estadisticas`.")
		return
	}
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredMessageUpdate}); err != nil {
		log.Printf("Acuse de estadísticas: %v", err)
		return
	}
	if denial := caseAccess(s, i.GuildID, i.Member.User.ID, ""); denial != "" {
		editPanel(s, i, []discordgo.MessageComponent{discordgo.TextDisplay{Content: "Acceso denegado: " + denial + "."}})
		return
	}
	showStats(s, i, m, days)
}
