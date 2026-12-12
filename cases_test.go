package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
	"sentinel/internal/automod"
)

func TestConfirmCaseDeniesUnknownTargetRole(t *testing.T) {
	m := automod.NewManager(filepath.Join(t.TempDir(), "config.json"))
	t.Cleanup(m.CloseImages)
	if err := m.UpdateConfig("100", func(c *automod.Config) { c.ReviewImages = true }); err != nil {
		t.Fatal(err)
	}
	s, err := discordgo.New("")
	if err != nil {
		t.Fatal(err)
	}
	var kicks int
	var reply discordgo.WebhookEdit
	s.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch call := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion); call {
		case "POST /interactions/1/token/callback":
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
			kicks++
			w.WriteHeader(http.StatusNoContent)
		case "PATCH /webhooks/2/token/messages/@original":
			if err := json.NewDecoder(r.Body).Decode(&reply); err != nil {
				t.Fatal(err)
			}
			w.WriteString(`{}`)
		default:
			t.Fatalf("unexpected Discord request: %s", call)
		}
		return w.Result(), nil
	})
	m.HandleScam(s, &discordgo.Message{ID: "5", GuildID: "100", ChannelID: "6", Author: &discordgo.User{ID: "4"}}, "scam", "", nil)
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
	if reply.Content == nil || !strings.Contains(*reply.Content, "no se pudo verificar la jerarquía") {
		t.Errorf("expected an explanation of the unverified hierarchy, got %+v", reply)
	}
}
