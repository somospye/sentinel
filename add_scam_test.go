package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
	"sentinel/internal/automod"
)

func TestScamDecisionFromTheNotice(t *testing.T) {
	m, path := reviewManager(t)
	var reply discordgo.Message
	var kicks int
	s := reviewSession(t, &reply, &kicks)
	base := s.Client.Transport
	var edited string
	s.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/channels/6/messages/50") {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			edited = string(body)
			w := httptest.NewRecorder()
			w.WriteString(`{}`)
			return w.Result(), nil
		}
		return base.RoundTrip(r)
	})
	seedPendingCase(t, path, "100", automod.Case{ID: "5", UserID: "4", Status: "closed", Reason: "Mismos enlaces en varios canales", Links: []string{"premio.example"}})

	var notice discordgo.Message
	raw := `{"id":"50","channel_id":"6","components":[{"type":17,"accent_color":15158332,"components":[{"type":10,"content":"aviso"},{"type":1,"components":[
		{"type":2,"style":4,"label":"Guardar como estafa","custom_id":"scam:save:5"},{"type":2,"style":2,"label":"No es estafa","custom_id":"scam:clear:5"},{"type":2,"style":2,"label":"Ver caso","custom_id":"case:view:5"}]}]}]}`
	if err := json.Unmarshal([]byte(raw), &notice); err != nil {
		t.Fatal(err)
	}
	press := func(id string, permissions int64) {
		t.Helper()
		reply = discordgo.Message{}
		decideScam(s, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
			ID: "1", AppID: "2", Token: "token", GuildID: "100", Message: &notice, Type: discordgo.InteractionMessageComponent,
			Member: &discordgo.Member{User: &discordgo.User{ID: "3"}, Permissions: permissions},
			Data:   discordgo.MessageComponentInteractionData{CustomID: id},
		}}, m)
	}

	press("scam:save:5", discordgo.PermissionBanMembers)
	if !strings.Contains(reply.Content, "enlaces: 1 de 1") {
		t.Fatalf("respuesta: %q", reply.Content)
	}
	if strings.Contains(edited, "scam:") || !strings.Contains(edited, "case:view:5") || !strings.Contains(edited, "Guardado como estafa por") {
		t.Fatalf("aviso editado: %s", edited)
	}
	edited = ""
	press("scam:clear:5", discordgo.PermissionBanMembers)
	if !strings.Contains(reply.Content, "ya estaba decidido") || edited != "" {
		t.Fatalf("segunda decisión: %q %s", reply.Content, edited)
	}
	c, err := m.GetCase("100", "5")
	if err != nil || c.Verdict != automod.VerdictScam || c.Reviewer != "3" || kicks != 0 {
		t.Fatalf("caso: %+v (err=%v)", c, err)
	}
}

func TestOnlyStaffCanChangeTheScamList(t *testing.T) {
	t.Setenv("ADMIN_ID", "")
	t.Setenv("MOD_ID", "20")
	for _, tc := range []struct {
		member *discordgo.Member
		want   bool
	}{
		{nil, false},
		{&discordgo.Member{}, false},
		{&discordgo.Member{Roles: []string{""}}, false},
		{&discordgo.Member{Roles: []string{"20"}}, true},
		{&discordgo.Member{Permissions: discordgo.PermissionKickMembers}, false},
		{&discordgo.Member{Permissions: discordgo.PermissionBanMembers}, true},
	} {
		if got := canAddScam(tc.member); got != tc.want {
			t.Errorf("%+v: %t", tc.member, got)
		}
	}
}
