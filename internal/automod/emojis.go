package automod

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/bwmarrin/discordgo"
)

// EmojiDir holds the icons that the bot uploads as its own emojis. They belong
// to the application, so no server slot or permission is needed. Each file is
// an icon in the accent colour of the cards that use it, such as "kick_red".
const EmojiDir = "assets/emojis"

// Unicode shown until the matching icon is uploaded, and in the tests.
var emojiFallback = map[string]string{
	"message": "💬",
	"scam":    "🚨",
	"warn":    "⚠️",
	"kick":    "👢",
	"mute":    "🔇",
	"trash":   "🗑️",
	"report":  "🚩",
	"success": "✅",
	"mod":     "🛡️",
	"channel": "📁",
	"stats":   "📊",
}

var emojiIDs struct {
	mu  sync.RWMutex
	ids map[string]string
}

func emojiID(name string) string {
	emojiIDs.mu.RLock()
	defer emojiIDs.mu.RUnlock()
	return emojiIDs.ids[name]
}

var iconTints = map[int]string{ColorDanger: "red", ColorWarning: "orange", ColorReview: "yellow", ColorSuccess: "green", ColorInfo: "blue"}

// tinted names the version of an icon that matches the colour of a card.
func tinted(icon string, color int) string { return icon + "_" + iconTints[color] }

func fallback(name string) string {
	icon, part, _ := strings.Cut(name, "_")
	if icon == "bar" && len(part) >= 2 { // a piece of a bar: side and how full it is
		if part[1] == '0' {
			return "▱"
		}
		return "▰"
	}
	return emojiFallback[icon]
}

// Emoji returns the text form of an icon.
func Emoji(name string) string {
	if id := emojiID(name); id != "" {
		return "<:" + name + ":" + id + ">"
	}
	return fallback(name)
}

// ButtonEmoji returns an icon for a button or a menu option.
func ButtonEmoji(name string) *discordgo.ComponentEmoji {
	if id := emojiID(name); id != "" {
		return &discordgo.ComponentEmoji{Name: name, ID: id}
	}
	return &discordgo.ComponentEmoji{Name: fallback(name)}
}

type emojiAPI interface {
	ApplicationEmojis(appID string, options ...discordgo.RequestOption) ([]*discordgo.Emoji, error)
	ApplicationEmojiCreate(appID string, data *discordgo.EmojiParams, options ...discordgo.RequestOption) (*discordgo.Emoji, error)
}

// SyncEmojis finds the icons by name and uploads the missing ones. Each bot
// application has its own IDs, so they are resolved at startup. An icon that
// fails keeps its Unicode fallback.
func SyncEmojis(api emojiAPI, appID, dir string) error {
	current, err := api.ApplicationEmojis(appID)
	if err != nil {
		return err
	}
	ids := map[string]string{}
	for _, e := range current {
		if e != nil && fallback(e.Name) != "" {
			ids[e.Name] = e.ID
		}
	}
	var failed []error
	files, err := filepath.Glob(filepath.Join(dir, "*.png"))
	if err != nil {
		return err
	}
	slices.Sort(files)
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".png")
		if fallback(name) == "" || ids[name] != "" {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		created, err := api.ApplicationEmojiCreate(appID, &discordgo.EmojiParams{Name: name, Image: "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)})
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", name, err))
			continue
		}
		ids[name] = created.ID
	}
	emojiIDs.mu.Lock()
	emojiIDs.ids = ids
	emojiIDs.mu.Unlock()
	return errors.Join(failed...)
}
