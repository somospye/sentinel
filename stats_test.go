package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestStatisticsCommandAndButtons(t *testing.T) {
	m, _ := reviewManager(t)
	var ack discordgo.InteractionResponse
	var body string
	var reply discordgo.Message
	var kicks int
	s := reviewSession(t, &reply, &kicks)
	next := s.Client.Transport
	s.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/callback"):
			if err := json.NewDecoder(r.Body).Decode(&ack); err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			w.WriteHeader(http.StatusNoContent)
			return w.Result(), nil
		case r.Method == http.MethodPatch:
			raw, _ := io.ReadAll(r.Body)
			body = string(raw)
			w := httptest.NewRecorder()
			w.WriteString(`{}`)
			return w.Result(), nil
		}
		return next.RoundTrip(r)
	})
	opt := &discordgo.ApplicationCommandInteractionDataOption{Name: "estadisticas", Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "periodo", Type: discordgo.ApplicationCommandOptionInteger, Value: float64(7)}}}
	i := &discordgo.Interaction{ID: "1", AppID: "2", Token: "token", GuildID: "100", Member: &discordgo.Member{User: &discordgo.User{ID: "3"}}, Type: discordgo.InteractionApplicationCommand, Data: discordgo.ApplicationCommandInteractionData{Name: "moderacion", Options: []*discordgo.ApplicationCommandInteractionDataOption{opt}}}
	handleCases(s, &discordgo.InteractionCreate{Interaction: i}, m)
	if ack.Data == nil || ack.Data.Flags&discordgo.MessageFlagsEphemeral == 0 || !strings.Contains(body, "últimos 7 días") || !strings.Contains(body, `"flags":32768`) {
		t.Fatalf("comando: %s", body)
	}
	i.Type, i.Data = discordgo.InteractionMessageComponent, discordgo.MessageComponentInteractionData{CustomID: "stats:90"}
	changeStatsPeriod(s, &discordgo.InteractionCreate{Interaction: i}, m)
	if ack.Type != discordgo.InteractionResponseDeferredMessageUpdate || !strings.Contains(body, "últimos 90 días") {
		t.Fatalf("botón: %s", body)
	}
	body = ""
	i.Member.User.ID = "4" // without permission to kick
	changeStatsPeriod(s, &discordgo.InteractionCreate{Interaction: i}, m)
	if !strings.Contains(body, "Acceso denegado") || strings.Contains(body, "estafas") {
		t.Fatalf("permisos: %s", body)
	}
}
