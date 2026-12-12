//go:build native

package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bwmarrin/discordgo"
	ort "github.com/yalue/onnxruntime_go"
	"sentinel/internal/automod"
)

func TestNativeAddScamRejectsTruncatedPNG(t *testing.T) {
	ort.SetSharedLibraryPath(automod.GetSharedLibPath())
	if err := ort.InitializeEnvironment(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ort.DestroyEnvironment() })

	const guild = "100"
	root := t.TempDir()
	dir := filepath.Join(root, "references", guild)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	var valid bytes.Buffer
	if err := png.Encode(&valid, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "original.png"), valid.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	loadAndDetect := func() *automod.Manager {
		t.Helper()
		m := automod.NewManager(filepath.Join(root, "config.json"))
		t.Cleanup(m.CloseImages)
		m.LoadGuildReferences()
		if m.Scanner == nil {
			t.Fatal("scanner unavailable")
		}
		if hit, err := m.Scanner.CompareGuild(guild, img); err != nil || !hit {
			t.Fatalf("original reference not detected: hit=%t err=%v", hit, err)
		}
		return m
	}
	m := loadAndDetect()

	// Remove the IEND chunk: the PNG dimensions remain readable, but full decoding fails.
	truncated := valid.Bytes()[:valid.Len()-12]
	var downloads atomic.Int32
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloads.Add(1)
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(truncated)
	}))
	defer cdn.Close()

	s, err := discordgo.New("")
	if err != nil {
		t.Fatal(err)
	}
	var ack, replies int
	s.Client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v"+discordgo.APIVersion) {
		case "POST /interactions/1/token/callback":
			var resp discordgo.InteractionResponse
			if err := json.NewDecoder(r.Body).Decode(&resp); err != nil {
				t.Fatal(err)
			}
			if resp.Type != discordgo.InteractionResponseDeferredChannelMessageWithSource || resp.Data == nil || resp.Data.Flags&discordgo.MessageFlagsEphemeral == 0 || downloads.Load() != 0 {
				t.Fatal("expected a private acknowledgement before download")
			}
			ack++
			w.WriteHeader(http.StatusNoContent)
		case "PATCH /webhooks/2/token/messages/@original":
			var reply discordgo.WebhookEdit
			if err := json.NewDecoder(r.Body).Decode(&reply); err != nil {
				t.Fatal(err)
			}
			if reply.Content == nil || !strings.HasPrefix(*reply.Content, "No se pudo activar la referencia.") || strings.Contains(*reply.Content, "Imagen agregada") {
				t.Fatalf("expected activation error, got %v", reply.Content)
			}
			replies++
			w.WriteString(`{}`)
		default:
			t.Fatalf("unexpected Discord request: %s %s", r.Method, r.URL.Path)
		}
		return w.Result(), nil
	})
	addScam(s, &discordgo.InteractionCreate{Interaction: &discordgo.Interaction{
		ID: "1", AppID: "2", Token: "token", GuildID: guild, Type: discordgo.InteractionApplicationCommand,
		Member: &discordgo.Member{Permissions: discordgo.PermissionBanMembers},
		Data: discordgo.ApplicationCommandInteractionData{Name: "add-scam", Options: []*discordgo.ApplicationCommandInteractionDataOption{{Name: "imagen", Type: discordgo.ApplicationCommandOptionAttachment, Value: "3"}},
			Resolved: &discordgo.ApplicationCommandInteractionDataResolved{Attachments: map[string]*discordgo.MessageAttachment{"3": {ID: "3", URL: cdn.URL, Filename: "truncado.png", ContentType: "image/png"}}}},
	}}, m)
	if ack != 1 || downloads.Load() != 1 || replies != 1 {
		t.Fatalf("acks=%d downloads=%d replies=%d", ack, downloads.Load(), replies)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "original.png" {
		t.Fatalf("catalog after rejection: %v, %v", entries, err)
	}
	loadAndDetect() // Fresh scanner: the match must come from the persisted catalog.
}
