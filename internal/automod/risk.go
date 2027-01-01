package automod

import (
	"crypto/sha256"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/bwmarrin/discordgo"
	"golang.org/x/net/idna"
	"golang.org/x/text/unicode/norm"
)

// New signals only request review. Legacy enforcement still uses the original text.
const reviewThreshold = 6
const riskUnavailable = -1

func normalizedText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFKD.String(s))
	return strings.Join(strings.Fields(s), " ")
}

func domain(name string) string {
	host, err := idna.Lookup.ToASCII(strings.TrimSuffix(name, "."))
	if err != nil || !strings.Contains(host, ".") {
		return ""
	}
	return strings.ToLower(host)
}

// A local operator-maintained feed; never fetch untrusted destinations.
func (m *Manager) loadReputation() {
	data, err := os.ReadFile(filepath.Join(filepath.Dir(m.configPath), "scam-domains.txt"))
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("Reputación no disponible: %v", err)
		}
		return
	}
	feed := map[string]bool{}
	for i, line := range strings.Split(string(data), "\n") {
		name, _, _ := strings.Cut(line, "#")
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		host := domain(name)
		if host == "" {
			log.Printf("Dominio inválido en línea %d", i+1)
			continue
		}
		feed[host] = true
	}
	m.reputation = feed
}

// loadScamLinks reads the links that each server saved as a scam.
func (m *Manager) loadScamLinks() {
	files, err := filepath.Glob(m.scamLinksPath("*"))
	if err != nil {
		log.Printf("Enlaces de estafa no disponibles: %v", err)
		return
	}
	m.scamLinks, m.scamLinkErrors = map[string]map[string]bool{}, map[string]error{}
	for _, file := range files {
		guild := filepath.Base(filepath.Dir(file))
		var list []string
		data, err := os.ReadFile(file)
		if err == nil {
			err = json.Unmarshal(data, &list)
		}
		if err != nil {
			log.Printf("Enlaces de estafa ilegibles en el servidor %s: %v", guild, err)
			m.scamLinkErrors[guild] = err
			continue
		}
		known := map[string]bool{}
		for _, entry := range list {
			if entry != "" {
				known[entry] = true
			}
		}
		m.scamLinks[guild] = known
	}
}

func (m *Manager) linkRisk(text string) int {
	score := 0
	for _, u := range parseLinks(text) {
		score = max(score, 1)
		if u.User != nil {
			score = max(score, 3)
		}
		if within(domain(u.Hostname()), m.reputation) {
			return reviewThreshold
		}
	}
	return score
}

// Strip only negated imperatives, not the rest of the message: a warning
// and an unrelated request may appear together.
var warning = regexp.MustCompile(`\b(?:(?:never|don t|do not) (?:share|send|verify)|(?:nunca|no) (?:compartas|envies|verifiques|debes compartir|debes enviar))\b`)

// Explainable bilingual intent classifier: distinguish an offer/request from
// a discussion of a topic. A single keyword never warrants a review.
func intentRisk(s string) int {
	words := " " + strings.Join(strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ") + " "
	has := func(terms ...string) bool {
		for _, term := range terms {
			if strings.Contains(words, " "+term+" ") {
				return true
			}
		}
		return false
	}
	reward := has("premio", "regalo", "gratis", "sorteo", "ganaste", "recompensa", "prize", "free", "giveaway", "winner", "reward", "airdrop")
	words = warning.ReplaceAllString(words, " ")
	request := has("reclama", "canjea", "verifica", "confirma", "envia", "comparte", "conecta", "ingresa", "me envies", "me compartas", "debes enviar", "debes compartir", "claim", "redeem", "verify", "send", "share", "connect", "login")
	secret := has("contrasena", "codigo de acceso", "frase semilla", "clave privada", "password", "seed phrase", "private key", "recovery code")
	urgency := has("urgente", "ahora", "expira", "ultima oportunidad", "urgent", "now", "expires", "immediately")
	switch {
	case request && secret:
		return reviewThreshold
	case request && reward:
		if urgency {
			return 5
		}
		return 4
	case urgency && (reward || request):
		return 3
	case reward || secret:
		return 2
	}
	return 0
}
func (m *Manager) contentRisk(text string) int {
	return intentRisk(normalizedText(text)) + m.linkRisk(text)
}

type campaign struct {
	author  string
	expires time.Time
}

func (m *Manager) textRisk(msg *discordgo.Message, now time.Time) int {
	text := normalizedText(msg.Content)
	if text == "" {
		return 0
	}
	if text != msg.Content {
		switch m.evaluateText(&discordgo.Message{Content: text}).reason {
		case ruleFailure:
			return riskUnavailable
		case "":
		default:
			return reviewThreshold
		}
	}
	risk := intentRisk(text) + m.linkRisk(msg.Content)
	if risk < 3 || risk >= reviewThreshold {
		return risk
	}
	// Only retain hashes of candidate messages. Edits by the same author
	// cannot supply the independent corroboration needed for this signal.
	key := sha256.Sum256([]byte(msg.GuildID + ":" + text))
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.campaigns == nil || len(m.campaigns) >= 4096 {
		m.campaigns = map[[32]byte]campaign{}
	}
	if c := m.campaigns[key]; now.Before(c.expires) {
		if c.author != msg.Author.ID {
			return risk + 3
		}
	} else {
		m.campaigns[key] = campaign{msg.Author.ID, now.Add(2 * time.Minute)}
	}
	return risk
}
