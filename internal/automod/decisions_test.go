package automod

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func decisionManager(t *testing.T, links ...string) *Manager {
	t.Helper()
	m := coverageManager(t)
	m.configPath = filepath.Join(t.TempDir(), "config.json")
	msg := &discordgo.Message{ID: "1", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "4"}}
	if err := m.startAction(nil, msg, repeatedLinkReason); err != nil {
		t.Fatal(err)
	}
	m.actionNotice(nil, msg, repeatedLinkReason, &ActionResult{MessageActions: MessageActions{Deletion: Applied}, Links: links}, evidence{})
	return m
}

func TestSaveScamStoresLinksOnlyOnce(t *testing.T) {
	m := decisionManager(t, "premio.example")
	text, err := m.SaveScam("2", "1", "9", nil)
	if err != nil || !strings.Contains(text, "enlaces: 1 de 1") {
		t.Fatalf("%q %v", text, err)
	}
	if _, err := m.SaveScam("2", "1", "8", nil); !errors.Is(err, ErrDecided) {
		t.Fatalf("segunda decisión: %v", err)
	}
	if err := m.NotScam("2", "1", "8"); !errors.Is(err, ErrDecided) {
		t.Fatalf("decisión contraria: %v", err)
	}
	c, err := m.GetCase("2", "1")
	if err != nil || c.Verdict != VerdictScam || c.Reviewer != "9" || c.Status != "closed" {
		t.Fatalf("caso: %+v (err=%v)", c, err)
	}
	// From now on one message is enough.
	s := &actionSession{}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: &discordgo.Message{ID: "5", GuildID: "2", ChannelID: "3", Author: &discordgo.User{ID: "6"}, Content: "mira [esto](https://premio.example/otra)"}})
	c, err = m.GetCase("2", "5")
	if err != nil || c.Reason != ScamLinkReason || s.deletes != 1 || s.timeouts != 1 {
		t.Fatalf("caso: %+v (err=%v) borrados=%d aislamientos=%d", c, err, s.deletes, s.timeouts)
	}
}

func TestFailedSaveCanBeRepeated(t *testing.T) {
	m := decisionManager(t) // the fixture scanner cannot store references
	if _, err := m.SaveScam("2", "1", "9", []string{"https://cdn.discordapp.com/attachments/1/2/evidence.jpg"}); err == nil || errors.Is(err, ErrDecided) {
		t.Fatalf("guardado sin detector: %v", err)
	}
	if c, err := m.GetCase("2", "1"); err != nil || c.Verdict != "" {
		t.Fatalf("la decisión debe seguir abierta: %+v (err=%v)", c, err)
	}
}

func TestNotScamCountsAsFalsePositive(t *testing.T) {
	m := decisionManager(t, "blog.example")
	if err := m.NotScam("2", "1", "9"); err != nil {
		t.Fatal(err)
	}
	if fp, fn, err := m.feedbackCounts("2"); err != nil || fp != 1 || fn != 0 {
		t.Fatalf("reportes: fp=%d fn=%d err=%v", fp, fn, err)
	}
	if c, err := m.GetCase("2", "1"); err != nil || c.Verdict != VerdictClean || m.hasScamLink("2", "https://blog.example") {
		t.Fatalf("caso: %+v (err=%v)", c, err)
	}
}
