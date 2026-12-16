package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"sentinel/internal/automod"
)

func reviewManager(t *testing.T) (*automod.Manager, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	m := automod.NewManager(path)
	t.Cleanup(m.CloseImages)
	return m, path
}

// seedPendingCase prepares a legacy or manually created pending case. Scam
// reference matches now act immediately; this keeps the case UI covered.
func seedPendingCase(t *testing.T, configPath, guild string, c automod.Case) {
	t.Helper()
	dir := filepath.Join(filepath.Dir(configPath), "cases")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, guild+".json")
	all := map[string]automod.Case{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &all); err != nil {
			t.Fatal(err)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	c.GuildID = guild
	c.ChannelID = "6"
	if c.Status == "" {
		c.Status = "pending"
	}
	if c.Result == "" {
		c.Result = "No se aplicó ninguna sanción; revisa el mensaje original."
	}
	c.CreatedAt = time.Now().UTC().Add(time.Duration(len(all)) * time.Millisecond)
	c.UpdatedAt = c.CreatedAt
	all[c.ID] = c
	b, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func reviewSession(t *testing.T, reply *discordgo.Message, kicks *int) *discordgo.Session {
	t.Helper()
	s, err := discordgo.New("")
	if err != nil {
		t.Fatal(err)
	}
	s.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch call := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion); call {
		case "POST /interactions/1/token/callback":
			var ack discordgo.InteractionResponse
			if err := json.NewDecoder(r.Body).Decode(&ack); err != nil {
				t.Fatal(err)
			}
			if ack.Type != discordgo.InteractionResponseDeferredChannelMessageWithSource || ack.Data == nil || ack.Data.Flags&discordgo.MessageFlagsEphemeral == 0 {
				t.Fatal("case interaction was not acknowledged privately")
			}
			w.WriteHeader(http.StatusNoContent)
		case "GET /guilds/100":
			w.WriteString(`{"id":"100","owner_id":"99"}`)
		case "GET /guilds/100/roles":
			w.WriteString(`[{"id":"100","position":0},{"id":"20","position":2,"permissions":"2"},{"id":"30","position":1}]`)
		case "GET /users/@me":
			w.WriteString(`{"id":"9"}`)
		case "GET /guilds/100/members/3", "GET /guilds/100/members/9":
			w.WriteString(`{"roles":["20"]}`)
		case "GET /guilds/100/members/4":
			// The known role is below the moderator, but role 31 has no known position.
			w.WriteString(`{"roles":["30","31"]}`)
		case "DELETE /guilds/100/members/4":
			(*kicks)++
			w.WriteHeader(http.StatusNoContent)
		case "PATCH /webhooks/2/token/messages/@original":
			*reply = discordgo.Message{}
			if err := json.NewDecoder(r.Body).Decode(reply); err != nil {
				t.Fatal(err)
			}
			w.WriteString(`{}`)
		default:
			t.Fatalf("unexpected Discord request: %s", call)
		}
		return w.Result(), nil
	})
	return s
}

func TestPendingCasesOpenOldestFromNextPage(t *testing.T) { checkCasePages(t, "pendientes") }
func TestUserCasesOpenOldestFromNextPage(t *testing.T)    { checkCasePages(t, "usuario") }

func checkCasePages(t *testing.T, command string) {
	t.Helper()
	m, path := reviewManager(t)
	var reply discordgo.Message
	var kicks int
	s := reviewSession(t, &reply, &kicks)
	option := &discordgo.ApplicationCommandInteractionDataOption{Name: command}
	if command == "usuario" {
		option.Options = []*discordgo.ApplicationCommandInteractionDataOption{{Name: "usuario", Type: discordgo.ApplicationCommandOptionUser, Value: "4"}}
	}
	add := func(id int, guild, user string) {
		seedPendingCase(t, path, guild, automod.Case{ID: strconv.Itoa(id), UserID: user, Reason: "Posible estafa · texto", ReviewOnly: true})
	}
	for n := 1; n <= 21; n++ {
		add(n, "100", "4")
		if command == "usuario" && n%5 == 0 {
			add(100+n, "100", "5")
			add(200+n, "200", "4")
		}
	}
	i := &discordgo.Interaction{ID: "1", AppID: "2", Token: "token", GuildID: "100", Member: &discordgo.Member{User: &discordgo.User{ID: "3"}}, Type: discordgo.InteractionApplicationCommand, Data: discordgo.ApplicationCommandInteractionData{Name: "casos", Options: []*discordgo.ApplicationCommandInteractionDataOption{option}}}
	open := func() { handleCases(s, &discordgo.InteractionCreate{Interaction: i}, m) }
	open()
	if len(reply.Components) != 2 {
		t.Fatalf("first page lacks navigation: %s", reply.Content)
	}
	menu := reply.Components[0].(*discordgo.ActionsRow).Components[0].(*discordgo.SelectMenu)
	if len(menu.Options) != 20 {
		t.Fatalf("first page has %d options", len(menu.Options))
	}
	for n, opt := range menu.Options {
		if opt.Value != strconv.Itoa(21-n) {
			t.Fatalf("option %d: unexpected case %s", n, opt.Value)
		}
	}
	var next string
	for _, component := range reply.Components[1].(*discordgo.ActionsRow).Components {
		if b := component.(*discordgo.Button); b.Label == "Siguiente" && !b.Disabled {
			next = b.CustomID
		}
	}
	if next == "" {
		t.Fatal("no next page button")
	}
	i.Type = discordgo.InteractionMessageComponent
	i.Data = discordgo.MessageComponentInteractionData{CustomID: next}
	open()
	menu = reply.Components[0].(*discordgo.ActionsRow).Components[0].(*discordgo.SelectMenu)
	if menu.Placeholder != "Ver caso" || len(menu.Options) != 1 || menu.Options[0].Value != "1" {
		t.Fatalf("oldest case missing: %+v", menu)
	}
	i.Data = discordgo.MessageComponentInteractionData{CustomID: menu.CustomID, Values: []string{menu.Options[0].Value}}
	open()
	if !strings.Contains(reply.Content, "Caso `1`\n") || !strings.Contains(reply.Content, "Estado: Pendiente") || kicks != 0 {
		t.Fatalf("unexpected detail: %s (kicks=%d)", reply.Content, kicks)
	}
}

func TestConfirmCaseDeniesRevokedKickPermission(t *testing.T) {
	m, path := reviewManager(t)
	var reply discordgo.Message
	var kicks, privateAcks, revokedReads int
	s := reviewSession(t, &reply, &kicks)
	base := s.Client.Transport
	revoked := false
	s.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/users/@me"), strings.HasSuffix(r.URL.Path, "/members/9"):
			t.Fatal("opening a case or denying access should not query the bot's roles")
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/members/4"):
			w := httptest.NewRecorder()
			w.WriteString(`{"roles":["30"]}`) // Known target role below the bot and moderator.
			return w.Result(), nil
		case revoked && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/members/3"):
			revokedReads++
			w := httptest.NewRecorder()
			w.WriteString(`{"roles":[]}`)
			return w.Result(), nil
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/callback"):
			privateAcks++ // reviewSession validates the ephemeral flag on each callback.
		}
		return base.RoundTrip(r)
	})
	seedPendingCase(t, path, "100", automod.Case{ID: "5", UserID: "4", Reason: "scam"})
	i := &discordgo.Interaction{ID: "1", AppID: "2", Token: "token", GuildID: "100", Type: discordgo.InteractionMessageComponent,
		Member: &discordgo.Member{User: &discordgo.User{ID: "3"}, Roles: []string{"20"}, Permissions: discordgo.PermissionKickMembers},
		Data:   discordgo.MessageComponentInteractionData{CustomID: "case:view:5"},
	}
	handleCases(s, &discordgo.InteractionCreate{Interaction: i}, m)
	var confirm string
	for _, row := range reply.Components {
		for _, component := range row.(*discordgo.ActionsRow).Components {
			if b, ok := component.(*discordgo.Button); ok && b.Label == "Expulsar sin borrar mensajes" && !b.Disabled {
				confirm = b.CustomID
			}
		}
	}
	if confirm == "" || privateAcks != 1 || !strings.Contains(reply.Content, "Estado: Pendiente") {
		t.Fatalf("expected pending case with confirmation button, got %q", reply.Content)
	}

	revoked = true // The interaction still carries the previously authorized snapshot.
	i.Data = discordgo.MessageComponentInteractionData{CustomID: confirm}
	handleCases(s, &discordgo.InteractionCreate{Interaction: i}, m)
	if privateAcks != 2 || revokedReads == 0 || !strings.Contains(reply.Content, "Acceso denegado") || kicks != 0 {
		t.Fatalf("private acknowledgements=%d fresh member reads=%d reply=%q kicks=%d", privateAcks, revokedReads, reply.Content, kicks)
	}
	c, err := m.GetCase("100", "5")
	if err != nil || c.Status != "pending" || c.Reviewer != "" {
		t.Fatalf("case after denial: status=%q reviewer=%q err=%v", c.Status, c.Reviewer, err)
	}
}

func TestConfirmCaseDeniesUnknownTargetRole(t *testing.T) {
	m, path := reviewManager(t)
	var reply discordgo.Message
	var kicks int
	s := reviewSession(t, &reply, &kicks)
	seedPendingCase(t, path, "100", automod.Case{ID: "5", UserID: "4", Reason: "scam"})
	handleCases(s, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID: "1", AppID: "2", Token: "token", GuildID: "100", Member: &discordgo.Member{User: &discordgo.User{ID: "3"}},
		Type: discordgo.InteractionMessageComponent, Data: discordgo.MessageComponentInteractionData{CustomID: "case:confirm:5"},
	}}, m)
	if kicks != 0 {
		t.Errorf("GuildMemberDelete requests: %d; want 0", kicks)
	}
	c, err := m.GetCase("100", "5")
	if err != nil || c.Status != "pending" || c.Reviewer != "" {
		t.Errorf("status=%q reviewer=%q err=%v; want pending without reviewer", c.Status, c.Reviewer, err)
	}
	if !strings.Contains(reply.Content, "no se pudo verificar la jerarquía") {
		t.Errorf("expected an explanation of the unverified hierarchy, got %+v", reply)
	}
}

func TestModerationReportAndStatus(t *testing.T) {
	m, _ := reviewManager(t)
	var reply discordgo.Message
	var kicks int
	s := reviewSession(t, &reply, &kicks)
	opt := &discordgo.ApplicationCommandInteractionDataOption{Name: "reportar", Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "mensaje", Value: "555"}, {Name: "tipo", Value: "fn"}}}
	i := &discordgo.Interaction{ID: "1", AppID: "2", Token: "token", GuildID: "100", Member: &discordgo.Member{User: &discordgo.User{ID: "3"}}, Type: discordgo.InteractionApplicationCommand, Data: discordgo.ApplicationCommandInteractionData{Name: "moderacion", Options: []*discordgo.ApplicationCommandInteractionDataOption{opt}}}
	handleCases(s, &discordgo.InteractionCreate{Interaction: i}, m)
	if !strings.Contains(reply.Content, "guardada") {
		t.Fatal(reply.Content)
	}
	opt.Name = "estado"
	opt.Options = nil
	handleCases(s, &discordgo.InteractionCreate{Interaction: i}, m)
	if !strings.Contains(reply.Content, "1 falsos negativos") || kicks != 0 {
		t.Fatal(reply.Content)
	}
}
