package main

import (
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"sentinel/internal/automod"

	"github.com/bwmarrin/discordgo"
	"github.com/joho/godotenv"

	ort "github.com/yalue/onnxruntime_go"
)

func main() {
	err := godotenv.Load(".env")
	if err != nil {
		log.Printf("Advertencia: Error cargando archivo .env (%s)", err)
	}

	fmt.Println("Cargando ONNX Runtime desde:", automod.GetSharedLibPath())
	ort.SetSharedLibraryPath(automod.GetSharedLibPath())

	e := ort.InitializeEnvironment()
	if e != nil {
		log.Printf("Error inicializando ONNX Runtime (%s): %v", automod.GetSharedLibPath(), e)
	}

	if len(os.Args) > 1 && os.Args[1] == "nsfw" {
		if !automod.TryNSFW(os.Stdout, os.Args[2:]) {
			os.Exit(1)
		}
		return
	}

	token := os.Getenv("BOT_TOKEN")
	if token == "" {
		log.Fatal("BOT_TOKEN no está configurado")
	}

	ownerID := os.Getenv("OWNER_ID")

	dg, err := discordgo.New("Bot " + token)
	if err != nil {
		log.Fatalf("Error creando sesión de Discord: %v", err)
	}

	dataDir := os.Getenv("SENTINEL_DATA_DIR")
	if dataDir == "" {
		dataDir = "."
	}
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		log.Fatal(err)
	}
	manager := automod.NewManager(filepath.Join(dataDir, "config.json"))
	if err := manager.ConfigError(); err != nil {
		log.Fatalf("Configuración ilegible: no se iniciará la moderación: %v", err)
	}
	scamPath := "./assets/scam"
	if manager.Scanner != nil {
		err = manager.Scanner.LoadScamImages(scamPath)
	}
	if err != nil {
		log.Printf("Advertencia: Error cargando imágenes de scam (%v)", err)
	}

	manager.LoadGuildReferences()

	dg.AddHandler(func(s *discordgo.Session, m *discordgo.MessageCreate) {
		manager.AnalyzeMessage(s, m)
	})

	dg.AddHandler(func(s *discordgo.Session, m *discordgo.MessageUpdate) {
		manager.AnalyzeMessageEdit(s, m)
	})

	dg.AddHandler(func(s *discordgo.Session, i *discordgo.InteractionCreate) {
		if i.GuildID == "" || i.Member == nil || i.Member.User == nil {
			if i.Type == discordgo.InteractionApplicationCommand || i.Type == discordgo.InteractionMessageComponent {
				privateReply(s, i, "Usa este comando dentro de tu servidor.")
			}
			return
		}
		if i.Type == discordgo.InteractionMessageComponent {
			if strings.HasPrefix(i.MessageComponentData().CustomID, "case:") {
				handleCases(s, i, manager)
				return
			}
			if strings.HasPrefix(i.MessageComponentData().CustomID, "scam:") {
				decideScam(s, i, manager)
				return
			}
			if strings.HasPrefix(i.MessageComponentData().CustomID, "stats:") {
				changeStatsPeriod(s, i, manager)
				return
			}
			if strings.HasPrefix(i.MessageComponentData().CustomID, "cfg:") {
				handleConfig(s, i, manager, ownerID)
			}
			return
		}
		if i.Type != discordgo.InteractionApplicationCommand {
			return
		}
		data := i.ApplicationCommandData()
		switch data.Name {
		case "casos", "moderacion":
			handleCases(s, i, manager)
		case "set", "config":
			handleConfig(s, i, manager, ownerID)
		case "add-scam":
			addScam(s, i, manager)
		}
	})

	dg.AddHandler(func(s *discordgo.Session, r *discordgo.GuildRoleCreate) {
		logRoleCreate(s, r, manager)
	})

	dg.AddHandler(func(s *discordgo.Session, r *discordgo.GuildRoleDelete) {
		if r == nil {
			return
		}
		manager.LogEventWithTargetAudit(s, r.GuildID, discordgo.AuditLogActionRoleDelete, r.RoleID, automod.Card{Color: automod.ColorDanger, Icon: "mod", Title: "Rol eliminado", Small: "ID `" + r.RoleID + "`"})
	})

	dg.AddHandler(func(s *discordgo.Session, r *discordgo.GuildRoleUpdate) {
		if r == nil || r.GuildRole == nil || r.Role == nil {
			return
		}
		entry := manager.FindAuditEntry(s, r.GuildID, discordgo.AuditLogActionRoleUpdate, r.Role.ID, time.Now())
		changeDetail := "<@&" + r.Role.ID + ">"
		executor := "Responsable no confirmado"

		if entry != nil {
			executor = fmt.Sprintf("Responsable probable: <@%s>, por la auditoría", entry.UserID)

			var changes []string
			for _, change := range entry.Changes {
				if change == nil || change.Key == nil {
					continue
				}
				key := string(*change.Key)
				switch key {
				case "name":
					changes = append(changes, fmt.Sprintf("**Nombre:** `%v` → `%v`", change.OldValue, change.NewValue))
				case "color":
					changes = append(changes, fmt.Sprintf("**Color:** `#%06X` → `#%06X`", forceInt64(change.OldValue), forceInt64(change.NewValue)))
				case "permissions":
					oldPerm := forceInt64(change.OldValue)
					newPerm := forceInt64(change.NewValue)
					added, removed := diffPermissions(oldPerm, newPerm)
					if len(added) > 0 {
						changes = append(changes, "**Permisos añadidos:** "+strings.Join(added, ", "))
					}
					if len(removed) > 0 {
						changes = append(changes, "**Permisos quitados:** "+strings.Join(removed, ", "))
					}
				case "hoist":
					status := "No"
					if value, ok := change.NewValue.(bool); ok && value {
						status = "Sí"
					}
					changes = append(changes, fmt.Sprintf("**Mostrar por separado:** `%v`", status))
				case "mentionable":
					status := "No"
					if value, ok := change.NewValue.(bool); ok && value {
						status = "Sí"
					}
					changes = append(changes, fmt.Sprintf("**Mencionable:** `%v`", status))
				default:
					fmt.Printf("DEBUG: Role change key ignored: %s\n", key)
				}
			}
			if len(changes) > 0 {
				changeDetail += "\n" + strings.Join(changes, "\n")
			}
		}

		manager.LogEvent(s, r.GuildID, automod.Card{Color: automod.ColorInfo, Icon: "mod", Title: "Rol actualizado", Body: changeDetail, Small: executor + " · ID `" + r.Role.ID + "`"})
	})

	dg.AddHandler(func(s *discordgo.Session, c *discordgo.ChannelCreate) {
		if c == nil || c.Channel == nil {
			return
		}
		manager.LogEventWithTargetAudit(s, c.GuildID, discordgo.AuditLogActionChannelCreate, c.ID, automod.Card{Color: automod.ColorSuccess, Icon: "channel", Title: "Canal creado", Body: "<#" + c.ID + "> · " + channelKind(c.Type), Small: "ID `" + c.ID + "`"})
	})

	dg.AddHandler(func(s *discordgo.Session, c *discordgo.ChannelDelete) {
		if c == nil || c.Channel == nil {
			return
		}
		manager.LogEventWithTargetAudit(s, c.GuildID, discordgo.AuditLogActionChannelDelete, c.ID, automod.Card{Color: automod.ColorDanger, Icon: "channel", Title: "Canal eliminado", Body: "`" + c.Name + "` · " + channelKind(c.Type), Small: "ID `" + c.ID + "`"})
	})

	dg.AddHandler(func(s *discordgo.Session, c *discordgo.ChannelUpdate) {
		if c == nil || c.Channel == nil {
			return
		}
		entry := manager.FindAuditEntry(s, c.GuildID, discordgo.AuditLogActionChannelUpdate, c.ID, time.Now())
		changeDetail := "<#" + c.ID + "> · " + channelKind(c.Type)
		executor := "Responsable no confirmado"

		if entry != nil {
			executor = fmt.Sprintf("Responsable probable: <@%s>, por la auditoría", entry.UserID)

			var changes []string
			for _, change := range entry.Changes {
				if change == nil || change.Key == nil {
					continue
				}
				key := string(*change.Key)
				switch key {
				case "name":
					changes = append(changes, fmt.Sprintf("**Nombre:** `%v` → `%v`", change.OldValue, change.NewValue))
				case "topic":
					changes = append(changes, "**Tema:** modificado")
				case "parent_id":
					changes = append(changes, "**Categoría:** cambiada")
				case "bitrate":
					oldB := forceInt64(change.OldValue) / 1000
					newB := forceInt64(change.NewValue) / 1000
					changes = append(changes, fmt.Sprintf("**Bitrate:** `%d kbps` → `%d kbps`", oldB, newB))
				}
			}
			if len(changes) > 0 {
				changeDetail += "\n" + strings.Join(changes, "\n")
			}
		}

		manager.LogEvent(s, c.GuildID, automod.Card{Color: automod.ColorInfo, Icon: "channel", Title: "Canal actualizado", Body: changeDetail, Small: executor + " · ID `" + c.ID + "`"})
	})

	dg.Identify.Intents = discordgo.IntentsGuildMessages | discordgo.IntentsMessageContent | discordgo.IntentsGuilds

	err = dg.Open()
	if err != nil {
		log.Fatalf("Error abriendo la conexión: %v", err)
	}

	// The first start uploads about 60 icons: moderation does not wait for them.
	go func(app string) {
		if err := automod.SyncEmojis(dg, app, automod.EmojiDir); err != nil {
			log.Printf("Iconos propios no disponibles; se usan emojis normales: %v", err)
		}
	}(dg.State.User.ID)

	commands := applicationCommands()

	fmt.Println("Comandos registrados...")
	for _, cmd := range commands {
		cmd.Contexts = &[]discordgo.InteractionContextType{discordgo.InteractionContextGuild}
		_, err := dg.ApplicationCommandCreate(dg.State.User.ID, "", cmd)
		if err != nil {
			log.Printf("No se pudo crear el comando '%v': %v", cmd.Name, err)
		} else {
			log.Printf("Comando '%v' registrado correctamente", cmd.Name)
		}
	}

	go func() {
		statuses := []string{"Vigilando %d usuarios", "Te veo", "Sentinel te vigila"}
		i := 0
		for {
			totalMembers := 0
			dg.State.RLock()
			for _, g := range dg.State.Guilds {
				totalMembers += g.MemberCount
			}
			dg.State.RUnlock()

			status := statuses[i%len(statuses)]
			if strings.Contains(status, "%d") {
				status = fmt.Sprintf(status, totalMembers)
			}

			dg.UpdateGameStatus(0, status)
			i++
			time.Sleep(30 * time.Second)
		}
	}()

	fmt.Println("El bot esta corriendo, presiona CTRL-C para salir.")
	sc := make(chan os.Signal, 1)
	signal.Notify(sc, syscall.SIGINT, syscall.SIGTERM, os.Interrupt)
	<-sc

	dg.Close()
	manager.CloseImages()
	ort.DestroyEnvironment()
}

func applicationCommands() []*discordgo.ApplicationCommand {
	return []*discordgo.ApplicationCommand{
		casesCommand,
		moderationCommand,
		{Name: "set", Description: "Muestra o cambia los ajustes de Sentinel", Options: configOptions()},
		{Name: "config", Description: "Configura y prueba Sentinel en este servidor", Options: []*discordgo.ApplicationCommandOption{
			{Name: "estado", Description: "Ver configuración y probar el canal de sanciones", Type: discordgo.ApplicationCommandOptionSubCommand},
			{Name: "ajustar", Description: "Cambiar canales, detección y política de revisión", Type: discordgo.ApplicationCommandOptionSubCommand, Options: configOptions()},
		}},
		{
			Name:        "add-scam",
			Description: "Añade una referencia de scam solo a este servidor",
			Options: []*discordgo.ApplicationCommandOption{
				{
					Type:        discordgo.ApplicationCommandOptionAttachment,
					Name:        "imagen",
					Description: "La imagen sospechosa",
					Required:    true,
				},
			},
		},
	}
}

func logRoleCreate(s *discordgo.Session, r *discordgo.GuildRoleCreate, manager *automod.Manager) {
	if r == nil || r.GuildRole == nil || r.Role == nil {
		return
	}
	manager.LogEventWithTargetAudit(s, r.GuildID, discordgo.AuditLogActionRoleCreate, r.Role.ID, automod.Card{Color: automod.ColorSuccess, Icon: "mod", Title: "Rol creado", Body: "<@&" + r.Role.ID + "> · `" + r.Role.Name + "`", Small: "ID `" + r.Role.ID + "`"})
}

func channelKind(t discordgo.ChannelType) string {
	switch t {
	case discordgo.ChannelTypeGuildText:
		return "texto"
	case discordgo.ChannelTypeGuildVoice:
		return "voz"
	case discordgo.ChannelTypeGuildCategory:
		return "categoría"
	case discordgo.ChannelTypeGuildNews:
		return "anuncios"
	case discordgo.ChannelTypeGuildStageVoice:
		return "escenario"
	case discordgo.ChannelTypeGuildForum:
		return "foro"
	case discordgo.ChannelTypeGuildMedia:
		return "multimedia"
	}
	return fmt.Sprintf("tipo %d", t)
}

func diffPermissions(oldPerm, newPerm int64) (added, removed []string) {
	permNames := map[int64]string{
		discordgo.PermissionAdministrator:      "Administrador",
		discordgo.PermissionManageGuild:        "Gestionar Servidor",
		discordgo.PermissionManageRoles:        "Gestionar Roles",
		discordgo.PermissionManageChannels:     "Gestionar Canales",
		discordgo.PermissionKickMembers:        "Expulsar Miembros",
		discordgo.PermissionBanMembers:         "Banear Miembros",
		discordgo.PermissionManageMessages:     "Gestionar Mensajes",
		discordgo.PermissionMentionEveryone:    "Mencionar Everyone",
		discordgo.PermissionManageWebhooks:     "Gestionar Webhooks",
		discordgo.PermissionManageNicknames:    "Gestionar Apodos",
		discordgo.PermissionViewAuditLogs:      "Ver Registro de Auditoría",
		discordgo.PermissionSendMessages:       "Enviar Mensajes",
		discordgo.PermissionEmbedLinks:         "Insertar Enlaces",
		discordgo.PermissionAttachFiles:        "Adjuntar Archivos",
		discordgo.PermissionReadMessageHistory: "Leer Historial de Mensajes",
		discordgo.PermissionAddReactions:       "Añadir Reacciones",
		discordgo.PermissionVoiceConnect:       "Conectar (Voz)",
		discordgo.PermissionVoiceSpeak:         "Hablar (Voz)",
		discordgo.PermissionVoiceMuteMembers:   "Silenciar Miembros (Voz)",
		discordgo.PermissionVoiceDeafenMembers: "Ensordecer Miembros (Voz)",
		discordgo.PermissionVoiceMoveMembers:   "Mover Miembros (Voz)",
		discordgo.PermissionVoiceUseVAD:        "Usar Actividad de Voz",
		0x00000100:                             "Prioridad de Palabra",
		0x00000200:                             "Video/Stream",
		discordgo.PermissionChangeNickname:     "Cambiar Apodo",
	}

	for bit, name := range permNames {
		if oldPerm&bit == 0 && newPerm&bit != 0 {
			added = append(added, name)
		}
		if oldPerm&bit != 0 && newPerm&bit == 0 {
			removed = append(removed, name)
		}
	}
	return
}

func forceInt64(v interface{}) int64 {
	if v == nil {
		return 0
	}
	switch val := v.(type) {
	case float64:
		return int64(val)
	case int64:
		return val
	case int:
		return int64(val)
	case string:
		var n int64
		_, err := fmt.Sscanf(val, "%v", &n)
		if err != nil {
			// Fallback para otros formatos
			fmt.Printf("Error convirtiendo string '%s' a int64: %v\n", val, err)
		}
		return n
	default:
		return 0
	}
}
