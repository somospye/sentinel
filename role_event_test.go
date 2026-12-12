package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
	"sentinel/internal/automod"
)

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
			var msg discordgo.MessageSend
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				t.Fatal(err)
			}
			const want = "Responsable no confirmado\nNombre: Moderación\nID: 400"
			if lookups != 1 || msg.Content != "" || len(msg.Embeds) != 1 {
				t.Fatalf("unexpected role notice: lookups=%d content=%q embeds=%d", lookups, msg.Content, len(msg.Embeds))
			}
			if embed := msg.Embeds[0]; embed.Title != "🆕 Rol Creado" || embed.Description != want {
				t.Fatalf("unexpected role notice: %q, %q", embed.Title, embed.Description)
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
