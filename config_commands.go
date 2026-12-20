package main

import (
	"fmt"
	"log"
	"strings"

	"github.com/bwmarrin/discordgo"
	"sentinel/internal/automod"
)

func privateReply(s *discordgo.Session, i *discordgo.InteractionCreate, text string) {
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseChannelMessageWithSource, Data: &discordgo.InteractionResponseData{Content: text, Flags: discordgo.MessageFlagsEphemeral}}); err != nil {
		log.Printf("Respuesta privada: %v", err)
	}
}

func configOptions() []*discordgo.ApplicationCommandOption {
	return []*discordgo.ApplicationCommandOption{
		{Name: "logs-sanctions", Description: "Canal para resultados de moderación", Type: discordgo.ApplicationCommandOptionChannel, ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText}},
		{Name: "logs-events", Description: "Canal para cambios de roles y canales", Type: discordgo.ApplicationCommandOptionChannel, ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText}},
		{Name: "deepseek-scam", Description: "Enviar imágenes con coincidencia local a DeepSeek para filtrar avisos de estafa (sin sanción)", Type: discordgo.ApplicationCommandOptionBoolean},
		{Name: "nsfw-detection", Description: "Analizar y censurar contenido NSFW", Type: discordgo.ApplicationCommandOptionBoolean},
		{Name: "gore", Description: "Revisar indicios claros de gore", Type: discordgo.ApplicationCommandOptionBoolean},
		{Name: "violencia", Description: "Revisar indicios claros de violencia física", Type: discordgo.ApplicationCommandOptionBoolean},
		{Name: "sensible", Description: "Revisar imágenes claramente sensibles", Type: discordgo.ApplicationCommandOptionBoolean},
		{Name: "semantica", Description: "Revisar la intención de texto y OCR con MiniLM local", Type: discordgo.ApplicationCommandOptionBoolean},
		{Name: "ocr", Description: "Analizar texto de imágenes localmente", Type: discordgo.ApplicationCommandOptionBoolean},
	}
}

func validateLogChannel(s *discordgo.Session, guild, id string) error {
	c, err := s.Channel(id)
	if err != nil || c.GuildID != guild || c.Type != discordgo.ChannelTypeGuildText {
		return fmt.Errorf("elige un canal de texto de este servidor")
	}
	p, err := s.UserChannelPermissions(s.State.User.ID, id)
	const need = discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionEmbedLinks | discordgo.PermissionAttachFiles
	if err != nil || p&need != need {
		return fmt.Errorf("revisa mis permisos para ver el canal, enviar mensajes, insertar enlaces y adjuntar archivos")
	}
	return nil
}

func configPanel(c automod.Config, detector, deepSeekConfigured bool) (string, []discordgo.MessageComponent) {
	channel := func(id string) string {
		if id == "" {
			return "Falta configurar"
		}
		return "<#" + id + ">"
	}
	nsfw := "Desactivado"
	if c.NSFWDetection {
		nsfw = "Solicitado · censura y aviso automáticos"
		if !detector {
			nsfw = "Solicitado · Detector no disponible"
		}
	}
	deepSeek := "desactivado"
	if c.DeepSeekScam {
		deepSeek = "se envían imágenes coincidentes para filtrar avisos"
		if !deepSeekConfigured {
			deepSeek = "sin clave · solo revisión local"
		}
	}
	text := fmt.Sprintf("**Configuración de Sentinel**\nSanciones: %s\nEventos: %s\nNSFW: %s\nImagen scam: solo revisión humana\nDeepSeek: %s\nElige el canal de sanciones abajo. Para otros ajustes usa `/config ajustar`.", channel(c.LogChannelID), channel(c.EventsChannelID), nsfw, deepSeek)
	flag := func(on bool) string {
		if on {
			return "sí"
		}
		return "no"
	}
	text += fmt.Sprintf("\nGore: %s · Violencia: %s · Sensible: %s · OCR: %s · Semántica: %s\nDisponibilidad y cobertura: `/moderacion estado`.", flag(c.GoreDetection), flag(c.ViolenceDetection), flag(c.SensitiveDetection), flag(c.OCRDetection), flag(c.SemanticDetection))
	rows := []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{MenuType: discordgo.ChannelSelectMenu, CustomID: "cfg:channel", Placeholder: "Elegir canal de sanciones", ChannelTypes: []discordgo.ChannelType{discordgo.ChannelTypeGuildText}, MaxValues: 1}}}}
	if c.LogChannelID != "" {
		rows = append(rows, configButton("Probar envío", "cfg:test:"+c.LogChannelID))
	}
	return text, rows
}
func configButton(label, id string) discordgo.ActionsRow {
	return discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.Button{Label: label, Style: discordgo.SecondaryButton, CustomID: id}}}
}

func handleConfig(s *discordgo.Session, i *discordgo.InteractionCreate, m *automod.Manager, owner string) {
	if i.Member == nil || i.Member.User == nil || i.GuildID == "" || (i.Member.User.ID != owner && i.Member.Permissions&(discordgo.PermissionManageGuild|discordgo.PermissionAdministrator) == 0) {
		privateReply(s, i, "Necesitas Gestionar servidor para cambiar o probar la configuración.")
		return
	}
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredChannelMessageWithSource, Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral}}); err != nil {
		log.Print(err)
		return
	}
	finish := func(text string, rows ...discordgo.MessageComponent) {
		if _, err := s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Components: &rows}); err != nil {
			log.Print(err)
		}
	}
	guild := i.GuildID
	var opts []*discordgo.ApplicationCommandInteractionDataOption
	if i.Type == discordgo.InteractionMessageComponent {
		d := i.MessageComponentData()
		cfg := m.ConfigFor(guild)
		switch {
		case d.CustomID == "cfg:channel" && len(d.Values) == 1:
			opts = []*discordgo.ApplicationCommandInteractionDataOption{{Name: "logs-sanctions", Value: d.Values[0]}}
		case cfg.LogChannelID != "" && d.CustomID == "cfg:test:"+cfg.LogChannelID:
			finish("¿Enviar un mensaje de prueba identificable a <#"+cfg.LogChannelID+">?", configButton("Confirmar envío", "cfg:send:"+cfg.LogChannelID))
			return
		case cfg.LogChannelID != "" && d.CustomID == "cfg:send:"+cfg.LogChannelID:
			if err := validateLogChannel(s, guild, cfg.LogChannelID); err != nil {
				finish(err.Error())
				return
			}
			if _, err := s.ChannelMessageSend(cfg.LogChannelID, "Prueba de Sentinel: este es el canal de sanciones. No se aplicó ninguna acción."); err != nil {
				finish("Discord rechazó el envío. Revisa los permisos del canal.")
				return
			}
			finish("Listo: mensaje de prueba enviado.")
			return
		default:
			finish("La configuración cambió. Vuelve a abrir `/config estado`.")
			return
		}
	} else {
		d := i.ApplicationCommandData()
		opts = d.Options
		if d.Name == "config" && len(opts) > 0 {
			opts = opts[0].Options
		}
	}
	if len(opts) > 0 {
		for _, o := range opts {
			if strings.HasPrefix(o.Name, "logs-") {
				id, ok := o.Value.(string)
				if !ok {
					finish("Canal no válido.")
					return
				}
				if err := validateLogChannel(s, guild, id); err != nil {
					finish(err.Error())
					return
				}
			}
		}
		err := m.UpdateConfig(guild, func(c *automod.Config) {
			for _, o := range opts {
				switch o.Name {
				case "logs-sanctions":
					c.LogChannelID = o.Value.(string)
				case "logs-events":
					c.EventsChannelID = o.Value.(string)
				case "deepseek-scam":
					c.DeepSeekScam = o.BoolValue()
				case "nsfw-detection":
					c.NSFWDetection = o.BoolValue()
				case "gore":
					c.GoreDetection = o.BoolValue()
				case "violencia":
					c.ViolenceDetection = o.BoolValue()
				case "sensible":
					c.SensitiveDetection = o.BoolValue()
				case "semantica":
					c.SemanticDetection = o.BoolValue()
				case "ocr":
					c.OCRDetection = o.BoolValue()
				}
			}
		})
		if err != nil {
			log.Printf("Guardar configuración: %v", err)
			finish("No se guardó ningún cambio. Pide al operador que revise el archivo de configuración y el disco.")
			return
		}
	}
	text, rows := configPanel(m.ConfigFor(guild), m.NSFW != nil, m.DeepSeekConfigured())
	finish(text, rows...)
}
