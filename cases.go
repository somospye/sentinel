package main

import (
	"fmt"
	"log"
	"strconv"
	"strings"

	"sentinel/internal/automod"

	"github.com/bwmarrin/discordgo"
)

var casesCommand = &discordgo.ApplicationCommand{Name: "casos", Description: "Buscar y revisar casos de moderación", Options: []*discordgo.ApplicationCommandOption{
	{Type: discordgo.ApplicationCommandOptionSubCommand, Name: "pendientes", Description: "Casos pendientes"},
	{Type: discordgo.ApplicationCommandOptionSubCommand, Name: "usuario", Description: "Casos por usuario", Options: []*discordgo.ApplicationCommandOption{{Type: discordgo.ApplicationCommandOptionUser, Name: "usuario", Description: "Usuario", Required: true}}},
	{Type: discordgo.ApplicationCommandOptionSubCommand, Name: "ver", Description: "Detalle de un caso", Options: []*discordgo.ApplicationCommandOption{{Type: discordgo.ApplicationCommandOptionString, Name: "id", Description: "ID del caso", Required: true}}},
}}

var caseStatus = map[string]string{"pending": "Pendiente", "executing": "En curso o por comprobar", "closed": "Cerrado", "confirmed": "Confirmado", "discarded": "Descartado", "failed": "Verificar en Discord"}

func caseReply(s *discordgo.Session, i *discordgo.InteractionCreate, text string, components []discordgo.MessageComponent) {
	if components == nil {
		components = []discordgo.MessageComponent{}
	}
	if _, err := s.InteractionResponseEdit(i.Interaction, &discordgo.WebhookEdit{Content: &text, Components: &components, AllowedMentions: &discordgo.MessageAllowedMentions{}}); err != nil {
		log.Printf("Respuesta de casos: %v", err)
	}
}

// Fetch guild, roles and members from REST; interaction role snapshots may be stale.
func caseAccess(s *discordgo.Session, guild, actor, target string) string {
	const unavailable = "no se pudieron verificar los permisos en Discord"
	g, e := s.Guild(guild)
	if e != nil {
		return unavailable
	}
	roles, e := s.GuildRoles(guild)
	if e != nil {
		return unavailable
	}
	a, e := s.GuildMember(guild, actor)
	if e != nil {
		return unavailable
	}
	rolemap := map[string]*discordgo.Role{}
	for _, r := range roles {
		rolemap[r.ID] = r
	}
	perms := func(m *discordgo.Member) int64 {
		var p int64
		if r := rolemap[guild]; r != nil {
			p = r.Permissions
		}
		for _, id := range m.Roles {
			if r := rolemap[id]; r != nil {
				p |= r.Permissions
			}
		}
		return p
	}
	can := func(m *discordgo.Member, id string) bool {
		return id == g.OwnerID || perms(m)&(discordgo.PermissionAdministrator|discordgo.PermissionKickMembers) != 0
	}
	if !can(a, actor) {
		return "faltan permisos actuales de expulsión"
	}
	if target == "" {
		return ""
	}
	bot, e := s.User("@me")
	if e != nil {
		return unavailable
	}
	b, e := s.GuildMember(guild, bot.ID)
	if e != nil {
		return unavailable
	}
	if !can(b, bot.ID) {
		return "al bot le falta permiso para expulsar"
	}
	if target == g.OwnerID || target == actor || target == bot.ID {
		return "objetivo protegido"
	}
	t, e := s.GuildMember(guild, target)
	if e != nil {
		return unavailable
	}
	highest := func(m *discordgo.Member) *discordgo.Role {
		top := rolemap[guild]
		if top == nil {
			return nil
		}
		for _, id := range m.Roles {
			r := rolemap[id]
			if r == nil { // The member and role catalog are separate Discord snapshots.
				return nil
			}
			if r.Position > top.Position {
				top = r
			}
		}
		return top
	}
	actorRole, botRole, targetRole := highest(a), highest(b), highest(t)
	if actorRole == nil || botRole == nil || targetRole == nil {
		return "no se pudo verificar la jerarquía de roles; vuelve a revisar el caso"
	}
	if (actor != g.OwnerID && actorRole.Position <= targetRole.Position) || botRole.Position <= targetRole.Position {
		return "jerarquía insuficiente"
	}
	return ""
}

func handleCases(s *discordgo.Session, i *discordgo.InteractionCreate, m *automod.Manager) {
	if err := s.InteractionRespond(i.Interaction, &discordgo.InteractionResponse{Type: discordgo.InteractionResponseDeferredChannelMessageWithSource, Data: &discordgo.InteractionResponseData{Flags: discordgo.MessageFlagsEphemeral}}); err != nil {
		log.Printf("Acuse de casos: %v", err)
		return
	}
	if i.GuildID == "" || i.Member == nil || i.Member.User == nil {
		caseReply(s, i, "Solo disponible en un servidor.", nil)
		return
	}
	actor := i.Member.User.ID
	if denial := caseAccess(s, i.GuildID, actor, ""); denial != "" {
		caseReply(s, i, "Acceso denegado: "+denial+".", nil)
		return
	}
	if i.Type == discordgo.InteractionApplicationCommand && i.ApplicationCommandData().Name == "moderacion" {
		caseReply(s, i, moderationReply(m, i.GuildID, actor, i.ApplicationCommandData().Options), nil)
		return
	}
	var action, id, user string
	page := 0
	if i.Type == discordgo.InteractionMessageComponent {
		parts := strings.SplitN(i.MessageComponentData().CustomID, ":", 3)
		if len(parts) != 3 || parts[0] != "case" {
			return
		}
		action, id = parts[1], parts[2]
		if action == "usuario" {
			user, id, _ = strings.Cut(id, ":")
		}
		if action == "pendientes" || action == "usuario" {
			var err error
			page, err = strconv.Atoi(id)
			if err != nil || page < 0 {
				caseReply(s, i, "Página no válida. Vuelve a abrir la lista de casos.", nil)
				return
			}
		}
		if action == "choose" && len(i.MessageComponentData().Values) == 1 {
			action, id = "view", i.MessageComponentData().Values[0]
		}
	} else if i.Type == discordgo.InteractionApplicationCommand {
		opts := i.ApplicationCommandData().Options
		if len(opts) != 1 {
			return
		}
		action = opts[0].Name
		if len(opts[0].Options) > 0 {
			v, _ := opts[0].Options[0].Value.(string)
			if action == "usuario" {
				user = v
			} else {
				id = v
			}
		}
	} else {
		return
	}
	if action == "pendientes" || action == "usuario" {
		showCasePage(s, i, m, action, user, page)
		return
	}
	if action == "close" {
		id, revision, _ := strings.Cut(id, ":")
		closed, err := m.CloseReferenceCase(i.GuildID, id, actor, revision)
		switch {
		case err != nil:
			log.Printf("Cerrar caso %s: %v", id, err)
			caseReply(s, i, "No se pudo cerrar. Vuelve a abrir el caso para ver su estado actual.", nil)
		case closed.AlertID == "":
			caseReply(s, i, "Caso cerrado sin sanción. No hay una alerta registrada.", nil)
		case !closed.RemoveAlert(s):
			caseReply(s, i, "Caso cerrado sin sanción. No pude retirar la alerta. Si aún aparece, puedes quitarla.", nil)
		default:
			caseReply(s, i, "Caso cerrado sin sanción. Se retiró la alerta.", nil)
		}
		return
	}
	c, err := m.GetCase(i.GuildID, id)
	if err != nil {
		caseReply(s, i, "Caso no disponible.", nil)
		return
	}
	if c.ReferenceMatch && (action == "discard" || action == "confirm") {
		caseReply(s, i, "Este botón ya no está disponible. Vuelve a abrir el caso.", nil)
		return
	}
	switch action {
	case "discard":
		err = m.DiscardCase(i.GuildID, id, actor)
		if err != nil {
			log.Printf("Descartar caso %s: %v", id, err)
			caseReply(s, i, "No se pudo descartar. Vuelve a abrir el caso para ver su estado.", nil)
		} else {
			caseReply(s, i, "Caso descartado.", nil)
		}
		return
	case "confirm":
		if denial := caseAccess(s, i.GuildID, actor, c.UserID); denial != "" {
			caseReply(s, i, "Acceso denegado: "+denial+".", nil)
		} else if err = m.ConfirmCase(s, i.GuildID, id, actor); err != nil {
			log.Printf("Confirmar caso %s: %v", id, err)
			caseReply(s, i, "No se pudo confirmar el resultado. Revisa el caso y el miembro en Discord antes de repetir la acción.", nil)
		} else {
			caseReply(s, i, "Kick aplicado; no se purgaron mensajes.", nil)
		}
		return
	case "view", "ver":
	default:
		caseReply(s, i, "Acción desconocida.", nil)
		return
	}
	showCase(s, i, c)
}

func showCasePage(s *discordgo.Session, i *discordgo.InteractionCreate, m *automod.Manager, action, user string, page int) {
	prefix, title := "case:pendientes:", "Pendientes"
	if action == "usuario" {
		if user == "" {
			caseReply(s, i, "Elige un miembro con `/casos usuario`.", nil)
			return
		}
		prefix, title = "case:usuario:"+user+":", "Historial de `"+user+"`"
	}
	list, err := m.ListCases(i.GuildID, user, action == "pendientes")
	if err != nil {
		log.Printf("Leer casos: %v", err)
		caseReply(s, i, "No se pudo leer la lista de casos. Avisa a quien mantiene el bot.", nil)
		return
	}
	const pageSize = 20
	last := max(0, len(list)-1) / pageSize
	page = min(page, last) // La cola puede reducirse mientras se revisa.
	var lines []string
	if last > 0 {
		lines = append(lines, fmt.Sprintf("%s · Página %d de %d", title, page+1, last+1))
	}
	start := page * pageSize
	var options []discordgo.SelectMenuOption
	for _, c := range list[start:min(start+pageSize, len(list))] {
		reason := []rune(c.Reason)
		options = append(options, discordgo.SelectMenuOption{Label: "Caso " + c.ID, Value: c.ID, Description: string(reason[:min(100, len(reason))])})
		lines = append(lines, fmt.Sprintf("`%s` · `%s` · %s", c.ID, c.UserID, caseStatus[c.Status]))
	}
	if len(lines) == 0 {
		lines = []string{"Sin resultados."}
	}
	var rows []discordgo.MessageComponent
	if len(options) > 0 {
		rows = []discordgo.MessageComponent{discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.SelectMenu{CustomID: "case:choose:list", Placeholder: "Ver caso", Options: options, MaxValues: 1}}}}
	}
	if last > 0 {
		rows = append(rows, discordgo.ActionsRow{Components: []discordgo.MessageComponent{
			discordgo.Button{Label: "Anterior", CustomID: prefix + strconv.Itoa(page-1), Style: discordgo.SecondaryButton, Disabled: page == 0},
			discordgo.Button{Label: "Siguiente", CustomID: prefix + strconv.Itoa(page+1), Style: discordgo.SecondaryButton, Disabled: page == last},
		}})
	}
	caseReply(s, i, strings.Join(lines, "\n"), rows)
}

func showCase(s *discordgo.Session, i *discordgo.InteractionCreate, c automod.Case) {
	var components []discordgo.MessageComponent
	if c.Status == "pending" {
		if c.ChannelID != "" {
			components = append(components, discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.Button{Label: "Consultar mensaje original", Style: discordgo.LinkButton, URL: fmt.Sprintf("https://discord.com/channels/%s/%s/%s", c.GuildID, c.ChannelID, c.ID)}}})
		}
		buttons := []discordgo.MessageComponent{discordgo.Button{Label: "Descartar", Style: discordgo.SecondaryButton, CustomID: "case:discard:" + c.ID}}
		if c.ReferenceMatch {
			buttons[0] = discordgo.Button{Label: "Cerrar sin sancionar", Style: discordgo.SecondaryButton, CustomID: "case:close:" + c.ID + ":" + c.Revision()}
		} else if !c.ReviewOnly {
			buttons = append(buttons, discordgo.Button{Label: "Expulsar sin borrar mensajes", Style: discordgo.DangerButton, CustomID: "case:confirm:" + c.ID})
		}
		components = append(components, discordgo.ActionsRow{Components: buttons})
	}
	caseReply(s, i, fmt.Sprintf("Caso `%s`\nUsuario: `%s`\nMotivo: %s\nEstado: %s\nResultado: %s\nFecha: %s", c.ID, c.UserID, c.Reason, caseStatus[c.Status], c.Result, c.CreatedAt.Format("2006-01-02 15:04 UTC")), components)
}
