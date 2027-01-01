package automod

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

var statsNow = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

func statsCase(reason string, daysAgo float64, change func(*Case)) Case {
	c := Case{UserID: "4", ChannelID: "11", Reason: reason, Status: "closed", CreatedAt: statsNow.Add(-time.Duration(daysAgo * 24 * float64(time.Hour)))}
	c.Deletion = Applied
	if change != nil {
		change(&c)
	}
	return c
}

func panelText(parts []discordgo.MessageComponent) string {
	var out []string
	for _, part := range parts[0].(discordgo.Container).Components {
		if text, ok := part.(discordgo.TextDisplay); ok {
			out = append(out, text.Content)
		}
	}
	return strings.Join(out, "\n")
}

func TestCountCases(t *testing.T) {
	s := countCases([]Case{
		statsCase(ScamImageReason, 0.1, func(c *Case) { c.Kick, c.Purge = Applied, &PurgeResult{DeletesConfirmed: 3} }),
		statsCase(campaignReason, 6, func(c *Case) { c.UserID, c.ChannelID, c.Timeout, c.Removed = "5", "12", Applied, 4 }),
		statsCase(repeatedLinkReason, 1, func(c *Case) { c.Verdict = VerdictClean }),
		statsCase("Spam", 2, nil),
		statsCase(baitReason, 3, func(c *Case) { c.Deletion, c.Status = "", "pending" }),
		statsCase(similarReason, 3, func(c *Case) { c.Deletion, c.Status = "", "discarded" }),
		statsCase(ScamImageReason, 3, func(c *Case) { c.Deletion = Rejected }),
		statsCase(ScamLinkReason, 8, nil),
		statsCase(ScamLinkReason, 15, nil),
	}, 7, 7, statsNow)
	if s.scams != 2 || s.before != 1 || s.members != 2 || s.falseAlarms != 1 || s.pending != 1 || s.reviewed != 1 {
		t.Fatalf("totales: %+v", s)
	}
	if !slices.Equal(s.kinds, []int{1, 1, 0, 0, 1}) || len(s.rows) != 7 || s.rows[0].n != 1 || s.rows[6].n != 1 {
		t.Fatalf("gráficas: %v %v", s.kinds, s.rows)
	}
	if s.removed != 4+4+1+1 || s.timeouts != 1 || s.kicks != 1 {
		t.Fatalf("acciones: %+v", s)
	}
	if !slices.Equal(s.channels, []channelCount{{"11", 2}, {"12", 1}}) {
		t.Fatalf("canales: %v", s.channels)
	}
}

func TestBar(t *testing.T) {
	for _, tc := range []struct {
		value, top int
		want       string
	}{{0, 0, "▱▱▱▱▱"}, {0, 9, "▱▱▱▱▱"}, {1, 1000, "▰▱▱▱▱"}, {5, 10, "▰▰▰▱▱"}, {9, 9, "▰▰▰▰▰"}} {
		if got := bar(tc.value, tc.top, "red"); got != tc.want {
			t.Errorf("bar(%d, %d) = %s, se esperaba %s", tc.value, tc.top, got, tc.want)
		}
	}
}

// Every row of the time chart says which days it covers and how many scams.
func TestTimeChartShowsDaysAndNumbers(t *testing.T) {
	cases := []Case{
		statsCase(ScamImageReason, 0.1, nil),
		statsCase(ScamImageReason, 0.2, nil),
		statsCase(ScamImageReason, 0.6, nil), // yesterday at 21:36
		statsCase(ScamLinkReason, 2, nil),
	}
	week := panelText(statsPanel(cases, 7, 0, 0, statsNow))
	want := "**Estafas por día**\n`Hoy   ` ▰▰▰▰▰ **2**\n`Ayer  ` ▰▰▰▱▱ **1**\n`mié 30` ▰▰▰▱▱ **1**\n`mar 29` ▱▱▱▱▱ **0**"
	if !strings.Contains(week, want) {
		t.Errorf("semana:\n%s", week)
	}
	month := panelText(statsPanel(cases, 30, 0, 0, statsNow))
	if !strings.Contains(month, "**Estafas cada 5 días**\n`28 dic-1 ene` ▰▰▰▰▰ **4**\n`23-27 dic   ` ▱▱▱▱▱ **0**") {
		t.Errorf("mes:\n%s", month)
	}
}

// Every piece that the code can ask for must exist as a file.
func TestStatsPanelWithItsOwnIcons(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("../..", EmojiDir, "*.png"))
	if err != nil || len(files) == 0 {
		t.Fatal("faltan los iconos", err)
	}
	ids := map[string]string{}
	for _, file := range files {
		ids[strings.TrimSuffix(filepath.Base(file), ".png")] = "1589012440387215410"
	}
	emojiIDs.ids = ids
	t.Cleanup(func() { emojiIDs.ids = nil })
	for _, kind := range statsKinds {
		for value := range 11 {
			if text := bar(value, 10, kind.color); strings.ContainsAny(text, "▰▱") {
				t.Fatalf("falta una pieza de la barra %s %d: %s", kind.color, value, text)
			}
		}
	}
	var cases []Case
	for i := range 400 {
		reason := []string{ScamImageReason, repeatedImageReason, ScamLinkReason, "Contenido NSFW", "Spam"}[i%5]
		cases = append(cases, statsCase(reason, float64(i%90), func(c *Case) {
			c.UserID, c.ChannelID = fmt.Sprint(i), fmt.Sprintf("158901244038721541%d", i%6)
			if i%7 == 0 {
				c.Status, c.Deletion = "pending", ""
			}
		}))
	}
	for _, p := range statsPeriods {
		parts := statsPanel(cases, p.days, 12, 5, statsNow)
		if n := utf8.RuneCountInString(panelText(parts)); n > 4000 {
			t.Errorf("%d días: %d caracteres", p.days, n)
		}
		if n := len(parts[0].(discordgo.Container).Components); n > 30 {
			t.Errorf("%d días: %d componentes", p.days, n)
		}
	}
	if path := os.Getenv("STATS_PREVIEW"); path != "" {
		previewStats(t, path)
	}
}

// previewStats writes sample panels for the design preview.
func previewStats(t *testing.T, path string) {
	perDay := []int{1, 0, 2, 1, 0, 0, 3, 1, 2, 0, 1, 4, 2, 1, 0, 2, 3, 5, 2, 1, 1, 0, 2, 6, 9, 4, 2, 1, 3, 2}
	reasons := []string{campaignReason, ScamImageReason, repeatedImageReason, campaignReason, ScamLinkReason, ScamImageReason, repeatedLinkReason}
	var cases []Case
	add := func(reason string, day float64, change func(*Case)) {
		cases = append(cases, statsCase(reason, day, change))
	}
	n := 0
	for i, count := range perDay {
		for range count {
			reason := reasons[n%len(reasons)]
			add(reason, float64(29-i)+.3, func(c *Case) {
				c.UserID, c.ChannelID = fmt.Sprint(n), []string{"1", "1", "2", "1", "3", "2"}[n%6]
				if c.Timeout, c.Removed = Applied, 4+n%3; reason == ScamImageReason {
					c.Timeout, c.Removed, c.Kick = "", 0, Applied
				}
			})
			n++
		}
	}
	for i := range 52 {
		add(ScamImageReason, 31+float64(i)/2, func(c *Case) { c.ChannelID = []string{"1", "2", "3", "1"}[i%4] })
	}
	for i := range 11 {
		add([]string{"Contenido NSFW", "Spam", "Spam Filter"}[i%3], float64(i)*2, func(c *Case) { c.UserID, c.ChannelID = fmt.Sprint(900+i), "3" })
	}
	for i := range 14 {
		add(baitReason, float64(i), func(c *Case) {
			if c.Deletion, c.Status = "", "discarded"; i < 3 {
				c.Status = "pending"
			}
		})
	}
	add(repeatedLinkReason, 4, func(c *Case) { c.Verdict = VerdictClean })
	out := map[string]any{}
	for _, p := range statsPeriods {
		out[fmt.Sprint(p.days)] = statsPanel(cases, p.days, 12, 5, statsNow)
	}
	data, err := json.Marshal(out)
	if err == nil {
		err = os.WriteFile(path, data, 0600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestStatsPanelWithoutData(t *testing.T) {
	text := panelText(statsPanel(nil, 30, 0, 1, statsNow))
	for _, want := range []string{"# 0 estafas frenadas", "0 cuentas sancionadas", "0 imágenes y 1 enlace"} {
		if !strings.Contains(text, want) {
			t.Errorf("falta %q en %q", want, text)
		}
	}
	if strings.Contains(text, "Qué se detectó") || strings.Contains(text, "periodo anterior") {
		t.Errorf("gráficas vacías: %q", text)
	}
}

func TestCampaignCountsItsRemovedMessages(t *testing.T) {
	f := newSpreadFixture(t)
	for i := range 3 {
		f.post(fmt.Sprint(i+1), fmt.Sprint(11+i), "gana dinero en https://premio.example", nil)
	}
	c, err := f.m.cases.Get("2", "3")
	if err != nil || c.Removed != 3 || c.removedMessages() != 3 {
		t.Fatalf("mensajes borrados: %d %v", c.Removed, err)
	}
}
