package automod

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Scams write the same link in many ways: bare, <hidden>, [with a text](url),
// hxxp, without scheme or with tracking parameters. A bare domain is not
// accepted: "main.py" or "node.js" would look like one.
var linkPattern = regexp.MustCompile(`(?i)\b(?:h(?:tt|xx)ps?://|www\.|(?:discord(?:app)?\.com/invite|(?:discord|dsc)\.gg|t\.me|bit\.ly|tinyurl\.com)/)[^\s<>"\x60\[\]|]+`)

func parseLinks(text string) []*url.URL {
	var out []*url.URL
	for _, raw := range linkPattern.FindAllString(norm.NFKC.String(text), -1) {
		raw = strings.TrimRight(raw, ".,;!)}*_~'")
		if scheme, rest, ok := strings.Cut(raw, "://"); ok {
			raw = strings.ReplaceAll(strings.ToLower(scheme), "x", "t") + "://" + rest
		} else {
			raw = "https://" + raw
		}
		if u, err := url.Parse(raw); err == nil {
			out = append(out, u)
		}
	}
	return out
}

// Sites where anyone publishes: only the exact address can be a scam.
var sharedHosts = map[string]bool{}

func init() {
	for _, host := range strings.Fields(`amazon.com bit.ly cutt.ly discord.com discord.gg discordapp.com discordapp.net
		dropbox.com dsc.gg facebook.com forms.gle giphy.com github.com gitlab.com githubusercontent.com goo.gl google.com
		gyazo.com ibb.co imgur.com instagram.com is.gd klipy.com linktr.ee live.com mediafire.com medium.com mega.nz
		microsoft.com notion.site notion.so pastebin.com paypal.com postimg.cc prnt.sc reddit.com roblox.com
		stackoverflow.com steamcommunity.com steampowered.com t.co t.me telegra.ph telegram.me tenor.com tiktok.com
		tinyurl.com twitch.tv twitter.com wa.me whatsapp.com wikipedia.org x.com youtu.be youtube.com`) {
		sharedHosts[host] = true
	}
}

// within tells whether host, or a domain above it, is in the list.
func within(host string, list map[string]bool) bool {
	for host != "" {
		if list[host] {
			return true
		}
		_, host, _ = strings.Cut(host, ".")
	}
	return false
}

// canonicalLink writes one destination always in the same way. It is empty for
// links that are normal in many channels: GIFs and references to a message.
func canonicalLink(u *url.URL) string {
	host := strings.TrimPrefix(domain(u.Hostname()), "www.")
	path := strings.TrimRight(u.EscapedPath(), "/")
	switch host {
	case "":
		return ""
	case "media.discordapp.net":
		host = "cdn.discordapp.com"
	case "discord.com", "discordapp.com", "ptb.discord.com", "canary.discord.com":
		if strings.HasPrefix(path, "/channels/") {
			return ""
		}
		host = "discord.com"
		if code, ok := strings.CutPrefix(path, "/invite/"); ok {
			host, path = "discord.gg", "/"+code
		}
	}
	if within(host, map[string]bool{"tenor.com": true, "giphy.com": true, "klipy.com": true}) {
		return ""
	}
	query := u.Query()
	if within(host, map[string]bool{"discordapp.com": true, "discordapp.net": true}) {
		query = nil // the signature of the same file changes
	}
	for name := range query {
		if strings.HasPrefix(name, "utm_") || slices.Contains([]string{"fbclid", "gclid", "igsh", "igshid", "ref", "si"}, name) {
			delete(query, name)
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return host + path
}

// linkSet returns the different destinations of a text, sorted.
func linkSet(text string) []string {
	var out []string
	for _, u := range parseLinks(text) {
		if link := canonicalLink(u); link != "" {
			out = append(out, link)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Mentions, custom emojis and dates, which carry a long identifier.
var discordToken = regexp.MustCompile(`<(?:a?:\w+:|@[&!]?|#|t:)\d+(?::\w)?>`)

// plainWords is the text without links, punctuation or Discord formatting.
func plainWords(text string) string {
	text = linkPattern.ReplaceAllString(norm.NFKC.String(text), " ")
	text = normalizedText(discordToken.ReplaceAllString(text, " "))
	return strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r) || strings.ContainsRune("<>|~`", r)
	}), " ")
}

func linkHost(link string) string {
	if end := strings.IndexAny(link, "/?"); end >= 0 {
		return link[:end]
	}
	return link
}

// scamEntry is what staff saves when a link is a scam: the whole domain or,
// on a shared site, that address only.
func scamEntry(link string) string {
	host := linkHost(link)
	switch {
	case !within(host, sharedHosts):
		return host
	case link == host:
		return "" // the front page of a shared site
	}
	return link
}

func scamEntries(links []string) []string {
	var out []string
	for _, link := range links {
		if entry := scamEntry(link); entry != "" && !slices.Contains(out, entry) {
			out = append(out, entry)
		}
	}
	return out
}

func (m *Manager) scamLinksPath(guild string) string {
	return filepath.Join(filepath.Dir(m.configPath), "references", guild, "links.json")
}

func (m *Manager) knownScamLink(guild, link string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	known := m.scamLinks[guild]
	return known[link] || within(linkHost(link), known)
}

// unknownScamLinks leaves out what this server already treats as a scam.
func (m *Manager) unknownScamLinks(guild string, links []string) []string {
	return slices.DeleteFunc(scamEntries(links), func(entry string) bool { return m.knownScamLink(guild, entry) })
}

func (m *Manager) hasScamLink(guild, text string) bool {
	return slices.ContainsFunc(linkSet(text), func(link string) bool { return m.knownScamLink(guild, link) })
}

func (m *Manager) addScamLinks(guild string, entries []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.scamLinkErrors[guild] != nil {
		return m.scamLinkErrors[guild] // never replace a list that could not be read
	}
	next := map[string]bool{}
	for entry := range m.scamLinks[guild] {
		next[entry] = true
	}
	for _, entry := range entries {
		next[entry] = true
	}
	list := make([]string, 0, len(next))
	for entry := range next {
		list = append(list, entry)
	}
	slices.Sort(list)
	path := m.scamLinksPath(guild)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err := writeJSON(path, list); err != nil {
		return err
	}
	if m.scamLinks == nil {
		m.scamLinks = map[string]map[string]bool{}
	}
	m.scamLinks[guild] = next
	return nil
}
