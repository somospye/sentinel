package main

import (
	"fmt"
	"github.com/bwmarrin/discordgo"
	"log"
	"sentinel/internal/automod"
	"strconv"
	"strings"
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
func caseAccess(s *discordgo.Session, guild, actor, target string) error {
	g, e := s.Guild(guild)
	if e != nil {
		return e
	}
	roles, e := s.GuildRoles(guild)
	if e != nil {
		return e
	}
	a, e := s.GuildMember(guild, actor)
	if e != nil {
		return e
	}
	bot, e := s.User("@me")
	if e != nil {
		return e
	}
	b, e := s.GuildMember(guild, bot.ID)
	if e != nil {
		return e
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
	if !can(a, actor) || (target != "" && !can(b, bot.ID)) {
		return fmt.Errorf("faltan permisos actuales de expulsión")
	}
	if target == "" {
		return nil
	}
	if target == g.OwnerID || target == actor || target == bot.ID {
		return fmt.Errorf("objetivo protegido")
	}
	t, e := s.GuildMember(guild, target)
	if e != nil {
		return e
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
		return fmt.Errorf("no se pudo verificar la jerarquía de roles; vuelve a revisar el caso")
	}
	if (actor != g.OwnerID && actorRole.Position <= targetRole.Position) || botRole.Position <= targetRole.Position {
		return fmt.Errorf("jerarquía insuficiente")
	}
	return nil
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
	if err := caseAccess(s, i.GuildID, actor, ""); err != nil {
		caseReply(s, i, "Acceso denegado o no se pudieron verificar permisos.", nil)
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
			caseReply(s, i, "Error leyendo casos: "+err.Error(), nil)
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
			options = append(options, discordgo.SelectMenuOption{Label: "Caso " + c.ID, Value: c.ID, Description: c.Reason})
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
		return
	}
	c, err := m.GetCase(i.GuildID, id)
	if err != nil {
		caseReply(s, i, "Caso no disponible.", nil)
		return
	}
	switch action {
	case "discard":
		err = m.DiscardCase(i.GuildID, id, actor)
		if err != nil {
			caseReply(s, i, "No se pudo descartar: "+err.Error(), nil)
		} else {
			caseReply(s, i, "Caso descartado.", nil)
		}
		return
	case "confirm":
		if err = caseAccess(s, i.GuildID, actor, c.UserID); err == nil {
			err = m.ConfirmCase(s, i.GuildID, id, actor)
		}
		if err != nil {
			caseReply(s, i, "No se pudo confirmar: "+err.Error(), nil)
		} else {
			caseReply(s, i, "Kick aplicado; no se purgaron mensajes.", nil)
		}
		return
	case "view", "ver":
	default:
		caseReply(s, i, "Acción desconocida.", nil)
		return
	}
	var components []discordgo.MessageComponent
	if c.Status == "pending" {
		if c.ChannelID != "" {
			components = append(components, discordgo.ActionsRow{Components: []discordgo.MessageComponent{discordgo.Button{Label: "Consultar mensaje original", Style: discordgo.LinkButton, URL: fmt.Sprintf("https://discord.com/channels/%s/%s/%s", c.GuildID, c.ChannelID, c.ID)}}})
		}
		buttons := []discordgo.MessageComponent{discordgo.Button{Label: "Descartar", Style: discordgo.SecondaryButton, CustomID: "case:discard:" + c.ID}}
		if !c.ReviewOnly {
			buttons = append(buttons, discordgo.Button{Label: "Expulsar sin borrar mensajes", Style: discordgo.DangerButton, CustomID: "case:confirm:" + c.ID})
		}
		components = append(components, discordgo.ActionsRow{Components: buttons})
	}
	caseReply(s, i, fmt.Sprintf("Caso `%s`\nUsuario: `%s`\nMotivo: %s\nEstado: %s\nResultado: %s\nFecha: %s", c.ID, c.UserID, c.Reason, caseStatus[c.Status], c.Result, c.CreatedAt.Format("2006-01-02 15:04 UTC")), components)
}
