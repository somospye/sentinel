package automod

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestLegacyActivityIsNotAssignedToAnyGuild(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config_activity.json")
	now := time.Now().UTC()
	valid := now.Add(-time.Hour)
	// Same member, both recent: neither expiration nor a different user can explain the result.
	if err := writeJSON(path, map[string]time.Time{"42": now, "100:42": valid}); err != nil {
		t.Fatal(err)
	}
	open := func() *Manager {
		m := NewManager(filepath.Join(dir, "config.json"))
		t.Cleanup(m.CloseImages)
		return m
	}
	want := map[string]time.Time{"100:42": valid}
	check := func(stage string, got map[string]time.Time) {
		t.Helper()
		if !maps.EqualFunc(got, want, time.Time.Equal) {
			t.Fatalf("%s: activity = %v, want %v", stage, got, want)
		}
	}
	m := open()
	check("initial load", m.LastActivity)

	// A new post in a different guild triggers a normal dirty save, without contacting Discord.
	msg := &discordgo.Message{ID: "1", GuildID: "200", Author: &discordgo.User{ID: "43"}, Content: "hola"}
	m.AnalyzeMessage(&actionSession{}, &discordgo.MessageCreate{Message: msg})
	posted := m.LastActivity["200:43"]
	if posted.Before(now) {
		t.Fatalf("new activity not recorded: %v", posted)
	}
	want["200:43"] = posted
	m.flushActivity()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]time.Time
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	check("saved file", saved)
	check("restart", open().LastActivity)
}
