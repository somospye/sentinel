package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
	"sentinel/internal/automod"
)

// sentCard returns the text of a notice made of one Components V2 container.
func sentCard(t *testing.T, body io.Reader) string {
	t.Helper()
	var msg struct {
		Content    string                 `json:"content"`
		Flags      discordgo.MessageFlags `json:"flags"`
		Components []struct {
			Components []struct {
				Content string `json:"content"`
			} `json:"components"`
		} `json:"components"`
	}
	if err := json.NewDecoder(body).Decode(&msg); err != nil {
		t.Fatal(err)
	}
	if msg.Content != "" || msg.Flags&discordgo.MessageFlagsIsComponentsV2 == 0 || len(msg.Components) != 1 || len(msg.Components[0].Components) == 0 {
		t.Fatalf("not a card: %+v", msg)
	}
	return msg.Components[0].Components[0].Content
}

func TestRoleCreatePublishesEventWhenAuditForbidden(t *testing.T) {
	m := &automod.Manager{GuildConfig: map[string]*automod.Config{"100": {EventsChannelID: "200", LogChannelID: "300"}}}
	s, err := discordgo.New("")
	if err != nil {
		t.Fatal(err)
	}
	var lookups, notices int
	s.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion) {
		case "GET /guilds/100/audit-logs":
			if r.URL.Query().Get("action_type") != strconv.Itoa(int(discordgo.AuditLogActionRoleCreate)) {
				t.Fatalf("unexpected audit query: %s", r.URL.RawQuery)
			}
			lookups++
			w.WriteHeader(http.StatusForbidden)
			w.WriteString(`{"code":50013,"message":"Missing Permissions"}`)
		case "POST /channels/200/messages":
			notices++
			const want = "**🛡️ Rol creado**\n<@&400> · `Moderación`\n-# Responsable no confirmado · ID `400`"
			if got := sentCard(t, r.Body); lookups != 1 || got != want {
				t.Fatalf("unexpected role notice: lookups=%d text=%q", lookups, got)
			}
			w.WriteString(`{}`)
		default:
			t.Fatalf("unexpected Discord request: %s %s", r.Method, r.URL.Path)
		}
		return w.Result(), nil
	})
	logRoleCreate(s, &discordgo.GuildRoleCreate{GuildRole: &discordgo.GuildRole{GuildID: "100", Role: &discordgo.Role{ID: "400", Name: "Moderación"}}}, m)
	if lookups != 1 || notices != 1 {
		t.Fatalf("audit lookups=%d, event notices=%d; want one each", lookups, notices)
	}
}
