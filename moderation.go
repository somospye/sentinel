package main

import (
	"github.com/bwmarrin/discordgo"
	"sentinel/internal/automod"
)

var moderationCommand = &discordgo.ApplicationCommand{Name: "moderacion", Description: "Cobertura y calidad de la moderación", Options: []*discordgo.ApplicationCommandOption{
	{Type: discordgo.ApplicationCommandOptionSubCommand, Name: "estado", Description: "Ver disponibilidad, cobertura y reportes"},
	{Type: discordgo.ApplicationCommandOptionSubCommand, Name: "estadisticas", Description: "Gráficas de estafas frenadas, sanciones y revisiones", Options: []*discordgo.ApplicationCommandOption{
		{Type: discordgo.ApplicationCommandOptionInteger, Name: "periodo", Description: "Días que se cuentan (30 si no eliges)", Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "7 días", Value: 7}, {Name: "30 días", Value: 30}, {Name: "90 días", Value: 90}}},
	}},
	{Type: discordgo.ApplicationCommandOptionSubCommand, Name: "reportar", Description: "Registrar o corregir la evaluación de un mensaje, sin sancionar", Options: []*discordgo.ApplicationCommandOption{
		{Type: discordgo.ApplicationCommandOptionString, Name: "mensaje", Description: "ID del mensaje", Required: true},
		{Type: discordgo.ApplicationCommandOptionString, Name: "tipo", Description: "Evaluación del equipo", Required: true, Choices: []*discordgo.ApplicationCommandOptionChoice{{Name: "Falso positivo", Value: "fp"}, {Name: "Falso negativo", Value: "fn"}}},
	}},
}}

// Invoked only after handleCases checks guild membership and live permissions.
func moderationReply(m *automod.Manager, guild, actor string, opts []*discordgo.ApplicationCommandInteractionDataOption) string {
	if len(opts) == 1 && opts[0] != nil {
		switch opts[0].Name {
		case "estado":
			return m.ModerationStatus(guild)
		case "reportar":
			var id, kind string
			for _, opt := range opts[0].Options {
				if opt == nil {
					continue
				}
				switch opt.Name {
				case "mensaje":
					id, _ = opt.Value.(string)
				case "tipo":
					kind, _ = opt.Value.(string)
				}
			}
			if err := m.RecordFeedback(guild, id, actor, kind); err == nil {
				return "Evaluación guardada. No se ha modificado ninguna sanción."
			}
		}
	}
	return "No se pudo procesar el reporte. Comprueba el ID del mensaje, el tipo y el almacenamiento."
}
