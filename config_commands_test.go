package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"sentinel/internal/automod"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// configSession gives the bot permission to post embeds in the selected channel.
func configSession(t *testing.T, guild, channel string) *discordgo.Session {
	t.Helper()
	s, err := discordgo.New("")
	if err != nil {
		t.Fatal(err)
	}
	s.State.User = &discordgo.User{ID: "9"}
	if err := s.State.GuildAdd(&discordgo.Guild{ID: guild,
		Channels: []*discordgo.Channel{{ID: channel, GuildID: guild}},
		Members:  []*discordgo.Member{{User: s.State.User}},
		Roles:    []*discordgo.Role{{ID: guild, Permissions: discordgo.PermissionViewChannel | discordgo.PermissionSendMessages | discordgo.PermissionEmbedLinks}},
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestHandleConfigRejectsEntireSetWhenSecondChannelIsInvalid(t *testing.T) {
	const guild = "100"
	path := filepath.Join(t.TempDir(), "config.json")
	m := automod.NewManager(path)
	t.Cleanup(m.CloseImages)
	before := automod.Config{LogChannelID: "10", EventsChannelID: "11", ReviewImages: true}
	if err := m.UpdateConfig(guild, func(c *automod.Config) { *c = before }); err != nil {
		t.Fatal(err)
	}

	s := configSession(t, guild, "20")

	var calls []string
	s.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		call := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion)
		calls = append(calls, call)
		w := httptest.NewRecorder()
		switch call {
		case "POST /interactions/1/token/callback":
			var ack discordgo.InteractionResponse
			if err := json.NewDecoder(r.Body).Decode(&ack); err != nil {
				t.Fatal(err)
			}
			if ack.Type != discordgo.InteractionResponseDeferredChannelMessageWithSource || ack.Data == nil || ack.Data.Flags&discordgo.MessageFlagsEphemeral == 0 {
				t.Fatal("expected a private deferred acknowledgement")
			}
			w.WriteHeader(http.StatusNoContent)
		case "GET /channels/20":
			w.WriteString(`{"id":"20","guild_id":"100","type":0}`)
		case "GET /channels/21":
			w.WriteString(`{"id":"21","guild_id":"200","type":0}`) // text channel, but in another guild
		case "PATCH /webhooks/2/token/messages/@original":
			var reply discordgo.WebhookEdit
			if err := json.NewDecoder(r.Body).Decode(&reply); err != nil {
				t.Fatal(err)
			}
			if reply.Content == nil || *reply.Content != "elige un canal de texto de este servidor" {
				t.Fatalf("expected invalid-channel error, got %+v", reply)
			}
			w.WriteString(`{}`)
		default:
			t.Fatalf("unexpected Discord request: %s", call)
		}
		return w.Result(), nil
	})
	i := &discordgo.Interaction{ID: "1", AppID: "2", Token: "token", GuildID: guild, Type: discordgo.InteractionApplicationCommand,
		Member: &discordgo.Member{User: &discordgo.User{ID: "3"}, Permissions: discordgo.PermissionManageGuild},
		Data: discordgo.ApplicationCommandInteractionData{Name: "set", Options: []*discordgo.ApplicationCommandInteractionDataOption{
			{Name: "logs-sanctions", Type: discordgo.ApplicationCommandOptionChannel, Value: "20"},
			{Name: "logs-events", Type: discordgo.ApplicationCommandOptionChannel, Value: "21"},
		}},
	}
	handleConfig(s, &discordgo.InteractionCreate{Interaction: i}, m, "")
	want := []string{"POST /interactions/1/token/callback", "GET /channels/20", "GET /channels/21", "PATCH /webhooks/2/token/messages/@original"}
	if !slices.Equal(calls, want) {
		t.Fatalf("Discord requests: %v; want %v", calls, want)
	}
	if got := m.ConfigFor(guild); got != before {
		t.Fatalf("partial update in memory: %+v; want %+v", got, before)
	}
	reopened := automod.NewManager(path)
	t.Cleanup(reopened.CloseImages)
	if got := reopened.ConfigFor(guild); got != before {
		t.Fatalf("partial update on disk: %+v; want %+v", got, before)
	}
}

func TestHandleConfigSendsTestMessageOnlyAfterConfirmation(t *testing.T) {
	const guild, channel = "100", "20"
	m := automod.NewManager(filepath.Join(t.TempDir(), "config.json"))
	t.Cleanup(m.CloseImages)
	if err := m.UpdateConfig(guild, func(c *automod.Config) { c.LogChannelID = channel }); err != nil {
		t.Fatal(err)
	}
	s := configSession(t, guild, channel)

	// Each click gets its own interaction token. Only an edit of that click's
	// ephemeral acknowledgement can count as its private reply.
	click := func(token, button string, wantPosts int) discordgo.Message {
		t.Helper()
		var reply discordgo.Message
		var acks, posts, edits int
		s.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			call := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion)
			w := httptest.NewRecorder()
			switch call {
			case "POST /interactions/" + token + "/" + token + "/callback":
				var ack discordgo.InteractionResponse
				if err := json.NewDecoder(r.Body).Decode(&ack); err != nil {
					t.Fatal(err)
				}
				if ack.Type != discordgo.InteractionResponseDeferredChannelMessageWithSource || ack.Data == nil || ack.Data.Flags&discordgo.MessageFlagsEphemeral == 0 {
					t.Fatal("expected private acknowledgement")
				}
				acks++
				w.WriteHeader(http.StatusNoContent)
			case "GET /channels/20":
				w.WriteString(`{"id":"20","guild_id":"100","type":0}`)
			case "POST /channels/20/messages":
				var message discordgo.Message
				if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(message.Content, "Prueba de Sentinel") {
					t.Fatalf("not a test message: %q", message.Content)
				}
				posts++
				w.WriteString(`{"id":"30","channel_id":"20"}`)
			case "PATCH /webhooks/2/" + token + "/messages/@original":
				if acks != 1 || posts != wantPosts {
					t.Fatalf("at private reply: acknowledgements=%d posts=%d; want 1 and %d", acks, posts, wantPosts)
				}
				if err := json.NewDecoder(r.Body).Decode(&reply); err != nil {
					t.Fatal(err)
				}
				edits++
				w.WriteString(`{}`)
			default:
				t.Fatalf("unexpected Discord request: %s", call)
			}
			return w.Result(), nil
		})
		handleConfig(s, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
			ID: token, AppID: "2", Token: token, GuildID: guild, Type: discordgo.InteractionMessageComponent,
			Member: &discordgo.Member{User: &discordgo.User{ID: "3"}, Permissions: discordgo.PermissionManageGuild},
			Data:   discordgo.MessageComponentInteractionData{CustomID: button},
		}}, m, "")
		if acks != 1 || edits != 1 || posts != wantPosts {
			t.Fatalf("click %s: acknowledgements=%d replies=%d posts=%d; want 1, 1, %d", button, acks, edits, posts, wantPosts)
		}
		return reply
	}
	_, rows := configPanel(m.ConfigFor(guild), false)
	probe := rows[1].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	prompt := click("101", probe.CustomID, 0)
	if !strings.Contains(prompt.Content, "¿Enviar") || !strings.Contains(prompt.Content, "<#20>") || len(prompt.Components) != 1 {
		t.Fatalf("expected confirmation naming the channel, got %q", prompt.Content)
	}
	confirm := prompt.Components[0].(*discordgo.ActionsRow).Components[0].(*discordgo.Button)
	if confirm.Label != "Confirmar envío" {
		t.Fatalf("unexpected button: %+v", confirm)
	}
	if reply := click("102", confirm.CustomID, 1); reply.Content != "Listo: mensaje de prueba enviado." {
		t.Fatal(reply.Content)
	}
}

func TestConfigAdjustRecordsImagePolicyOnlyAfterSave(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	open := func() *automod.Manager {
		m := automod.NewManager(path)
		t.Cleanup(m.CloseImages)
		if err := m.ConfigError(); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := open()
	s := configSession(t, "100", "20")
	adjust := func(actor string, review bool) string {
		t.Helper()
		var reply discordgo.Message
		s.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion) {
			case "POST /interactions/1/token/callback":
				w.WriteHeader(http.StatusNoContent)
			case "PATCH /webhooks/2/token/messages/@original":
				if err := json.NewDecoder(r.Body).Decode(&reply); err != nil {
					t.Fatal(err)
				}
				w.WriteString(`{}`)
			default:
				t.Fatalf("unexpected Discord request: %s %s", r.Method, r.URL.Path)
			}
			return w.Result(), nil
		})
		handleConfig(s, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
			ID: "1", AppID: "2", Token: "token", GuildID: "100", Type: discordgo.InteractionApplicationCommand,
			Member: &discordgo.Member{User: &discordgo.User{ID: actor}, Permissions: discordgo.PermissionManageGuild},
			Data: discordgo.ApplicationCommandInteractionData{Name: "config", Options: []*discordgo.ApplicationCommandInteractionDataOption{
				{Name: "ajustar", Type: discordgo.ApplicationCommandOptionSubCommand, Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "revisar-imagenes", Type: discordgo.ApplicationCommandOptionBoolean, Value: review}}},
			}},
		}}, m, "")
		return reply.Content
	}
	for _, choice := range []struct {
		actor  string
		review bool
	}{{"31", true}, {"32", false}} {
		start := time.Now()
		reply := adjust(choice.actor, choice.review)
		end := time.Now()
		if !strings.Contains(reply, "Configuración de Sentinel") {
			t.Fatal(reply)
		}
		m = open()
		c := m.ConfigFor("100")
		if c.ReviewImages != choice.review || c.ImagePolicyChosenBy != choice.actor || c.ImagePolicyChosenAt.Before(start) || c.ImagePolicyChosenAt.After(end) {
			t.Fatalf("incorrect persisted choice: %+v", c)
		}
		if other := m.ConfigFor("200"); other != (automod.Config{}) {
			t.Fatalf("choice leaked across guilds: %+v", other)
		}
	}
	before := m.ConfigFor("100")
	// Take the storage directory offline so CreateTemp fails even with elevated permissions.
	if err := os.Rename(dir, dir+"-offline"); err != nil {
		t.Fatal(err)
	}
	if reply := adjust("33", true); !strings.Contains(reply, "No se guardó ningún cambio") {
		t.Fatal(reply)
	}
	if got := m.ConfigFor("100"); got != before {
		t.Fatalf("failed save changed live policy: %+v", got)
	}
	if err := os.Rename(dir+"-offline", dir); err != nil {
		t.Fatal(err)
	}
	if got := open().ConfigFor("100"); got != before {
		t.Fatalf("failed save changed persisted policy: %+v", got)
	}
}

func TestRetiredVisualFiltersAreNotOffered(t *testing.T) {
	for _, option := range configOptions() {
		switch option.Name {
		case "gore", "violencia", "sensible", "revisar-sexual":
			t.Errorf("unvalidated filter offered: %s", option.Name)
		}
	}
	text, _ := configPanel(automod.Config{GoreDetection: true, NSFWDetection: true}, true)
	if !strings.Contains(text, "sin cobertura") || !strings.Contains(text, "experimental") || !strings.Contains(text, "sin sanción automática") {
		t.Fatal(text)
	}
}

func TestConfigPanelExplainsNextStepAndUnavailableDetector(t *testing.T) {
	cfg := automod.Config{NSFWDetection: true, ReviewImages: true}
	text, rows := configPanel(cfg, false)
	if len(rows) != 1 || !strings.Contains(text, "Falta configurar") || !strings.Contains(text, "Detector no disponible") || !strings.Contains(text, "Revisión por moderadores") {
		t.Fatal(text)
	}
	cfg.LogChannelID = "123"
	text, rows = configPanel(cfg, false)
	if !strings.Contains(text, "<#123>") || len(rows) != 2 {
		t.Fatal(text)
	}
	button := rows[1].(discordgo.ActionsRow).Components[0].(discordgo.Button)
	if button.CustomID != "cfg:test:123" {
		t.Fatal("el panel no debe enviar la prueba sin confirmación", button)
	}
}
