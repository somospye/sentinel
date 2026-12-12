package automod

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRestoreConfigAndPendingCase(t *testing.T) {
	const guild, other = "100", "200"
	settings := Config{LogChannelID: "301", EventsChannelID: "302", NSFWDetection: true, ReviewImages: true}
	pending := Case{GuildID: guild, ID: "401", UserID: "501", Reason: "scam", Status: "pending"}
	backup := t.TempDir()

	// The source directory is removed when the backup subtest returns.
	if !t.Run("backup", func(t *testing.T) {
		source := t.TempDir()
		m := NewManager(filepath.Join(source, "config.json"))
		t.Cleanup(m.CloseImages)
		if err := m.UpdateConfig(guild, func(c *Config) { *c = settings }); err != nil {
			t.Fatal(err)
		}
		if err := m.cases.create(pending); err != nil {
			t.Fatal(err)
		}
		if err := os.CopyFS(backup, os.DirFS(source)); err != nil {
			t.Fatal(err)
		}
	}) {
		return
	}

	restored := t.TempDir()
	if err := os.CopyFS(restored, os.DirFS(backup)); err != nil {
		t.Fatal(err)
	}
	m := NewManager(filepath.Join(restored, "config.json"))
	t.Cleanup(m.CloseImages)
	if err := m.ConfigError(); err != nil {
		t.Fatal(err)
	}
	if got := m.ConfigFor(guild); got != settings {
		t.Errorf("restored config: got %+v, want %+v", got, settings)
	}
	c, err := m.GetCase(guild, pending.ID)
	if err != nil || c.Status != pending.Status || c.Reason != pending.Reason || c.GuildID != guild || c.ID != pending.ID || c.UserID != pending.UserID {
		t.Errorf("restored case: %+v, err=%v", c, err)
	}
	if got := m.ConfigFor(other); got != (Config{}) {
		t.Errorf("another guild inherited settings: %+v", got)
	}
	if _, err := m.GetCase(other, pending.ID); err == nil {
		t.Error("another guild can open the restored case")
	}
	if list, err := m.ListCases(other, "", true); err != nil || len(list) != 0 {
		t.Errorf("other guild's pending cases: %+v, err=%v", list, err)
	}
}
