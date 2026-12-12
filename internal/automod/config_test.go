package automod

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUpdateConfigPublishesOnlyAfterSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	m := &Manager{configPath: path, GuildConfig: make(map[string]*Config)}
	if err := m.UpdateConfig("a", func(c *Config) { c.LogChannelID = "original" }); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m.configPath = filepath.Join(path, "not-a-directory")
	if err := m.UpdateConfig("a", func(c *Config) { c.LogChannelID = "new" }); err == nil {
		t.Fatal("se esperaba un error de escritura")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) || m.GetLogChannel("a") != "original" {
		t.Fatal("se perdió la configuración anterior")
	}
}
