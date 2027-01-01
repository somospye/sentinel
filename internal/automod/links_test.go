package automod

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLinkSetRecognizesEveryWayToWriteALink(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"https://premio.example/gana", []string{"premio.example/gana"}},
		{"<https://premio.example/gana>", []string{"premio.example/gana"}},
		{"[haz clic](https://premio.example/gana)", []string{"premio.example/gana"}},
		{"HTTPS://WWW.Premio.Example/gana/?utm_source=x&fbclid=1.", []string{"premio.example/gana"}},
		{"hxxps://premio.example/gana", []string{"premio.example/gana"}},
		{"www.premio.example/gana!", []string{"premio.example/gana"}},
		{"ｈｔｔｐｓ://premio.example/gana", []string{"premio.example/gana"}},
		{"entra en discord.gg/abc", []string{"discord.gg/abc"}},
		{"https://discord.com/invite/abc", []string{"discord.gg/abc"}},
		{"https://premio.example/?id=2 https://premio.example/?id=2", []string{"premio.example?id=2"}},
		{"https://b.example https://a.example", []string{"a.example", "b.example"}},
		{"https://media.discordapp.net/attachments/1/2/a.png?ex=1", []string{"cdn.discordapp.com/attachments/1/2/a.png"}},
		{"https://tenor.com/view/risa-1", nil},
		{"https://discord.com/channels/1/2/3", nil},
		{"edita main.py y node.js, versión 1.2.3", nil},
	} {
		if got := linkSet(tc.text); !slices.Equal(got, tc.want) {
			t.Errorf("%q: %v; se esperaba %v", tc.text, got, tc.want)
		}
	}
}

func TestSavedScamLinksCoverTheDomainOrTheExactAddress(t *testing.T) {
	m := &Manager{configPath: filepath.Join(t.TempDir(), "config.json")}
	links := linkSet("https://promo.premio.example/gana https://bit.ly/abc https://youtube.com")
	entries := m.unknownScamLinks("2", links)
	if want := []string{"bit.ly/abc", "promo.premio.example"}; !slices.Equal(entries, want) {
		t.Fatalf("entradas: %v", entries)
	}
	if err := m.addScamLinks("2", entries); err != nil {
		t.Fatal(err)
	}
	if left := m.unknownScamLinks("2", links); len(left) != 0 {
		t.Fatalf("ya guardados: %v", left)
	}
	// What was saved survives a restart.
	m = &Manager{configPath: m.configPath}
	m.loadScamLinks()
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"https://promo.premio.example/otra", true},
		{"hxxp://a.promo.premio.example", true},
		{"https://bit.ly/abc", true},
		{"https://bit.ly/otro", false},
		{"https://premio.example", false},
		{"https://youtube.com/watch?v=1", false},
		{"promo.premio.example sin ser enlace", false},
	} {
		if got := m.hasScamLink("2", tc.text); got != tc.want {
			t.Errorf("%q: %t", tc.text, got)
		}
	}
	if m.hasScamLink("3", "https://bit.ly/abc") {
		t.Error("la lista es de cada servidor")
	}
	// A damaged list is never replaced.
	if err := os.WriteFile(m.scamLinksPath("2"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	m.loadScamLinks()
	if err := m.addScamLinks("2", []string{"otro.example"}); err == nil {
		t.Error("una lista ilegible no debe sobrescribirse")
	}
}
