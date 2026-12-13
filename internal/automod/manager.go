package automod

import (
	"encoding/json"
	"fmt"
	"image"
	"maps"
	"os"
	"path/filepath"

	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/dlclark/regexp2"
)

const ScamImageReason = "Imagen Scam"

type BotSession interface {
	GuildMemberDelete(guildID, userID string, options ...discordgo.RequestOption) error
	GuildChannels(guildID string, options ...discordgo.RequestOption) ([]*discordgo.Channel, error)
	ChannelMessages(channelID string, limit int, beforeID, afterID, aroundID string, options ...discordgo.RequestOption) ([]*discordgo.Message, error)
	ChannelMessageDelete(channelID, messageID string, options ...discordgo.RequestOption) error
	ChannelMessagesBulkDelete(channelID string, messages []string, options ...discordgo.RequestOption) error
	ChannelMessageSendComplex(channelID string, data *discordgo.MessageSend, options ...discordgo.RequestOption) (*discordgo.Message, error)
	GuildMemberTimeout(guildID, userID string, until *time.Time, options ...discordgo.RequestOption) error
}

type Config struct {
	SemanticDetection   bool      `json:"semantic_detection,omitempty"`
	ReviewSexual        bool      `json:"review_sexual,omitempty"`
	GoreDetection       bool      `json:"gore_detection,omitempty"`
	ViolenceDetection   bool      `json:"violence_detection,omitempty"`
	SensitiveDetection  bool      `json:"sensitive_detection,omitempty"`
	OCRDetection        bool      `json:"ocr_detection,omitempty"`
	ReviewImages        bool      `json:"review_images"`
	ImagePolicyChosenBy string    `json:"image_policy_chosen_by,omitempty"`
	ImagePolicyChosenAt time.Time `json:"image_policy_chosen_at,omitzero"`
	LogChannelID        string    `json:"log_channel_id"`
	EventsChannelID     string    `json:"events_channel_id"`
	NSFWDetection       bool      `json:"nsfw_detection"`
}

type Manager struct {
	semantic       *semanticModel
	campaigns      map[[32]byte]campaign
	monitor        monitoring
	cache          imageCache
	graphic        graphicClassifier
	ocr            func(image.Image) (string, error)
	reputation     map[string]bool
	imageJobs      imageJobs
	cases          *CaseStore
	Scanner        ImageScanner
	NSFW           NSFWClassifier
	ScamFilters    []*regexp2.Regexp
	SpamFilters    []IFilter
	GuildConfig    map[string]*Config
	mu             sync.RWMutex
	seen           map[string]time.Time
	nextSweep      time.Time
	activityDirty  bool
	activityErr    error
	messageHistory map[string][]messageEntry
	configErr      error
	configPath     string
	activityPath   string
	LastActivity   map[string]time.Time
}

type messageEntry struct {
	Content   string
	Timestamp time.Time
}

func NewManager(configPath string) *Manager {
	m := &Manager{
		cases:       NewCaseStore(filepath.Join(filepath.Dir(configPath), "cases")),
		ScamFilters: GetScamFilterList(),
		SpamFilters: SpamFilterList,
		GuildConfig: make(map[string]*Config),

		messageHistory: make(map[string][]messageEntry),
		LastActivity:   make(map[string]time.Time),
		configPath:     configPath,
		activityPath:   strings.TrimSuffix(configPath, ".json") + "_activity.json",
	}
	if scanner := CLIPScan(); scanner != nil {
		m.Scanner = scanner
	}
	m.LoadConfig()
	m.LoadActivity()
	m.recoverReviews()

	nsfw, err := NewNSFWDetector()
	if err != nil {
		fmt.Printf("Advertencia: no se pudo cargar el detector NSFW: %v\n", err)
	} else {
		m.NSFW = nsfw
		fmt.Println("Detector NSFW cargado (vit-base-nsfw-detector)")
	}

	m.loadDetectors()
	return m
}

func (m *Manager) UpdateConfig(guildID string, update func(*Config)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.configErr != nil {
		return m.configErr
	}
	var cfg Config
	if previous := m.GuildConfig[guildID]; previous != nil {
		cfg = *previous
	}
	update(&cfg)
	next := maps.Clone(m.GuildConfig)
	next[guildID] = &cfg
	if err := writeJSON(m.configPath, next); err != nil {
		return err
	}
	m.GuildConfig = next
	return nil
}

func (m *Manager) GetLogChannel(guildID string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cfg, ok := m.GuildConfig[guildID]; ok {
		return cfg.LogChannelID
	}
	return ""
}

func (m *Manager) GetEventsChannel(guildID string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cfg, ok := m.GuildConfig[guildID]; ok {
		return cfg.EventsChannelID
	}
	return ""
}

func (m *Manager) ConfigError() error { m.mu.RLock(); defer m.mu.RUnlock(); return m.configErr }

func (m *Manager) ConfigFor(guildID string) Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if c := m.GuildConfig[guildID]; c != nil {
		return *c
	}
	return Config{}
}

func (m *Manager) IsNSFWEnabled(guildID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cfg, ok := m.GuildConfig[guildID]; ok {
		return cfg.NSFWDetection
	}
	return false
}

func countImageAttachments(attachments []*discordgo.MessageAttachment) int {
	count := 0
	for _, att := range attachments {
		if isImageAttachment(att) {
			count++
		}
	}
	return count
}

func isImageAttachment(att *discordgo.MessageAttachment) bool {
	if att == nil {
		return false
	}
	if legacyImageAttachment(att) || strings.HasPrefix(strings.ToLower(att.ContentType), "image/") || (att.Width > 0 && att.Height > 0 && !strings.HasPrefix(strings.ToLower(att.ContentType), "video/")) {
		return true
	}

	// Algunos payloads (incluidas ediciones) pueden no traer ContentType.
	switch strings.ToLower(filepath.Ext(att.Filename)) {
	case ".avif", ".heic", ".svg", ".tiff", ".apng":
		return true
	}

	return false
}

func (m *Manager) isSpamming(guildID, userID, content string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := guildID + ":" + userID
	history := m.messageHistory[key]

	var newHistory []messageEntry
	duplicates := 0
	for _, entry := range history {
		if now.Sub(entry.Timestamp) < 5*time.Second {
			newHistory = append(newHistory, entry)
			if strings.TrimSpace(content) != "" && entry.Content == content {
				duplicates++
			}
		}
	}

	newHistory = append(newHistory, messageEntry{Content: content, Timestamp: now})
	m.messageHistory[key] = newHistory

	// Detectar 5 mensajes cualesquiera o 3 mensajes idénticos
	return len(newHistory) >= 5 || duplicates >= 2
}

func (m *Manager) LogEvent(s *discordgo.Session, guildID string, embed *discordgo.MessageEmbed) {
	channelID := m.GetEventsChannel(guildID)
	if channelID != "" {
		s.ChannelMessageSendEmbed(channelID, embed)
	}
}

func (m *Manager) LoadConfig() {
	m.mu.Lock()
	defer m.mu.Unlock()

	data, err := os.ReadFile(m.configPath)
	if err != nil {
		if !os.IsNotExist(err) {
			m.configErr = err
			fmt.Printf("Error leyendo configuración en %s: %v\n", m.configPath, err)
		}
		return
	}

	var loaded map[string]*Config
	err = json.Unmarshal(data, &loaded)
	if err == nil && loaded == nil {
		err = fmt.Errorf("se esperaba un objeto JSON")
	}
	for guild, config := range loaded {
		if guild == "" || config == nil {
			err = fmt.Errorf("configuración de servidor inválida")
			break
		}
	}
	m.configErr = err
	if err != nil {
		fmt.Printf("Configuración no válida; guardado bloqueado: %v\n", err)
		return
	}
	m.GuildConfig = loaded
}

// Expand coverage, not automatic penalties. Keep the original action scope
// separate from the common detector policy for new posts and edits.
func legacyImageAttachment(a *discordgo.MessageAttachment) bool {
	switch strings.ToLower(filepath.Ext(a.Filename)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	}
	return strings.HasPrefix(a.ContentType, "image/")
}
func legacyImageAction(msg *discordgo.Message, edit bool, last, now time.Time) bool {
	n := 0
	for _, a := range msg.Attachments {
		if !isImageAttachment(a) {
			continue
		}
		if !legacyImageAttachment(a) {
			return false
		}
		n++
	}
	if edit {
		return n >= 3
	}
	return n >= 2 || (n == 1 && (now.Sub(last) > 7*24*time.Hour || (msg.Member != nil && now.Sub(msg.Member.JoinedAt) < 7*24*time.Hour)))
}
