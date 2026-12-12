package automod

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStartupPreservesTruncatedConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	const truncated = `{"123":{"log_channel_id":"456"`
	if err := os.WriteFile(path, []byte(truncated), 0600); err != nil {
		t.Fatal(err)
	}

	m := NewManager(path)
	t.Cleanup(m.CloseImages)
	if m.ConfigError() == nil {
		t.Fatal("startup did not report the truncated config")
	}
	if err := m.UpdateConfig("123", func(c *Config) { c.LogChannelID = "789" }); err == nil {
		t.Fatal("update accepted after loading a truncated config")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != truncated {
		t.Fatalf("config.json changed: got %q, want %q", got, truncated)
	}
}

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
