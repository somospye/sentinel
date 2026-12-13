package automod

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/bwmarrin/discordgo"
)

// No signed URLs or message contents. Interrupted work is reconciled with
// the case store, never replayed as a sanction after a restart.
type journalEntry struct {
	Guild, Channel, Message, User string
	Images                        int
}

func (m *Manager) beginJournal(msg *discordgo.Message, n int) (string, error) {
	if m.configPath == "" {
		return "", nil
	}
	dir := filepath.Join(filepath.Dir(m.configPath), "analysis")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, rand.Text()+".json")
	err := writeJSON(path, journalEntry{msg.GuildID, msg.ChannelID, msg.ID, msg.Author.ID, n})
	if err != nil {
		return "", err
	}
	return path, nil
}
func (m *Manager) recoverReviews() {
	dir := filepath.Join(filepath.Dir(m.configPath), "analysis")
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		log.Printf("Registro de análisis no disponible: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		var j journalEntry
		if err != nil || json.Unmarshal(data, &j) != nil || !validID(j.Guild) || !validID(j.Channel) || !validID(j.Message) || !validID(j.User) || j.Images < 1 {
			log.Printf("Registro de análisis ilegible, conservado: %s", e.Name())
			continue
		}
		meta := &discordgo.Message{GuildID: j.Guild, ChannelID: j.Channel, ID: j.Message, Author: &discordgo.User{ID: j.User}}
		if m.review(nil, meta, fmt.Sprintf("UNKNOWN · análisis interrumpido (%d imágenes)", j.Images), true) {
			m.monitor.update(j.Guild, func(c *coverage) { c.Recovered += j.Images })
			if err := os.Remove(path); err != nil {
				log.Printf("Registro no cerrado: %v", err)
			}
		}
	}
}
