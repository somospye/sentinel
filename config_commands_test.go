package main

import (
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
	"sentinel/internal/automod"
)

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
