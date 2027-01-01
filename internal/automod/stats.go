package automod

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

// Periods of the panel, in days, and how many rows the time chart has in each.
// Closed cases are kept for 90 days.
var statsPeriods = []struct{ days, rows int }{{7, 7}, {30, 6}, {90, 6}}

const statsButtonID = "stats:"

// StatsDays accepts only the periods offered by the panel.
func StatsDays(days int) bool {
	for _, p := range statsPeriods {
		if p.days == days {
			return true
		}
	}
	return false
}

// Kinds of sanction, in the order of the panel. The first three are scams.
var statsKinds = []struct{ label, color string }{
	{"Imágenes", "red"},
	{"Repetidos", "orange"},
	{"Enlaces", "yellow"},
	{"Sexual", "blue"},
	{"Spam", "green"},
}

const statsScamKinds = 3

func statsKind(reason string) int {
	switch reason {
	case campaignReason, repeatedTextReason, repeatedImageReason, repeatedFileReason, repeatedLinkReason:
		return 1
	case ScamLinkReason, "Scam Phrase Filter":
		return 2
	case "Contenido NSFW":
		return 3
	}
	switch {
	case strings.HasPrefix(reason, ScamImageReason), reason == similarReason:
		return 0
	case strings.HasPrefix(reason, "Posible estafa"):
		return 2
	}
	return 4
}

func (c Case) sanctioned() bool {
	return c.Deletion == Applied || c.Timeout == Applied || c.Kick == Applied
}

func (c Case) removedMessages() int {
	if c.Removed > 0 {
		return c.Removed // a campaign
	}
	n := 0
	if c.Deletion == Applied {
		n++
	}
	if c.Purge != nil {
		n += c.Purge.DeletesConfirmed
	}
	return n
}

type channelCount struct {
	id string
	n  int
}

// timeRow counts the scams of some whole days.
type timeRow struct {
	from, to time.Time // first and last day
	n        int
}

var (
	shortDays   = [...]string{"dom", "lun", "mar", "mié", "jue", "vie", "sáb"}
	shortMonths = [...]string{"ene", "feb", "mar", "abr", "may", "jun", "jul", "ago", "sep", "oct", "nov", "dic"}
)

// label names the days of a row: "Hoy", "Ayer", "mié 30", "2-6 dic" or "28 dic-1 ene".
func (r timeRow) label(now time.Time) string {
	day := func(t time.Time) string { return fmt.Sprintf("%d %s", t.Day(), shortMonths[t.Month()-1]) }
	switch {
	case r.from.Equal(r.to) && r.to.Equal(midnight(now)):
		return "Hoy"
	case r.from.Equal(r.to) && r.to.Equal(midnight(now).AddDate(0, 0, -1)):
		return "Ayer"
	case r.from.Equal(r.to):
		return fmt.Sprintf("%s %d", shortDays[r.to.Weekday()], r.to.Day())
	case r.from.Month() == r.to.Month():
		return fmt.Sprintf("%d-%s", r.from.Day(), day(r.to))
	}
	return day(r.from) + "-" + day(r.to)
}

func midnight(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

type guildStats struct {
	scams, before                  int // before: the same time just before
	kinds                          []int
	rows                           []timeRow // oldest first
	removed, timeouts, kicks       int
	members                        int
	reviewed, pending, falseAlarms int
	channels                       []channelCount
}

// countCases needs no new data: everything comes from the stored cases. It
// counts whole days, today included, in the time zone of now.
func countCases(cases []Case, days, rows int, now time.Time) guildStats {
	s := guildStats{kinds: make([]int, len(statsKinds))}
	start := midnight(now).AddDate(0, 0, 1-days)
	previous := start.AddDate(0, 0, -days)
	for i := range rows {
		from := start.AddDate(0, 0, i*days/rows)
		s.rows = append(s.rows, timeRow{from: from, to: start.AddDate(0, 0, (i+1)*days/rows-1)})
	}
	members, channels := map[string]bool{}, map[string]int{}
	for _, c := range cases {
		kind := statsKind(c.Reason)
		scam := c.sanctioned() && kind < statsScamKinds && c.Verdict != VerdictClean
		if c.CreatedAt.After(now) {
			continue
		}
		if c.CreatedAt.Before(start) {
			if scam && !c.CreatedAt.Before(previous) {
				s.before++
			}
			continue
		}
		switch {
		case c.Verdict == VerdictClean:
			s.falseAlarms++
		case c.sanctioned():
			s.kinds[kind]++
			members[c.UserID] = true
			if c.ChannelID != "" {
				channels[c.ChannelID]++
			}
		}
		if scam {
			s.scams++
			i := len(s.rows) - 1
			for c.CreatedAt.Before(s.rows[i].from) {
				i--
			}
			s.rows[i].n++
		}
		s.removed += c.removedMessages()
		if c.Timeout == Applied {
			s.timeouts++
		}
		if c.Kick == Applied {
			s.kicks++
		}
		switch c.Status {
		case "pending":
			s.pending++
		case "discarded", "confirmed":
			s.reviewed++
		}
	}
	s.members = len(members)
	for id, n := range channels {
		s.channels = append(s.channels, channelCount{id, n})
	}
	slices.SortFunc(s.channels, func(a, b channelCount) int {
		if a.n != b.n {
			return b.n - a.n
		}
		return strings.Compare(a.id, b.id)
	})
	s.channels = s.channels[:min(3, len(s.channels))]
	return s
}

const barTiles = 5

// bar draws a rounded bar with five emojis, each one full, half full or empty.
func bar(value, top int, color string) string {
	half := 0
	if value > 0 && top > 0 {
		half = min(2*barTiles, max(1, (value*2*barTiles+top/2)/top))
	}
	var out strings.Builder
	for i := range barTiles {
		side, state := "m", min(3, max(0, half-2*i))
		switch i {
		case 0:
			side = "l"
		case barTiles - 1:
			side, state = "r", min(2, state)
		}
		name := fmt.Sprintf("bar_%s%d", side, state)
		if state > 0 {
			name += "_" + color
		}
		out.WriteString(Emoji(name))
	}
	return out.String()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func statsRow(value, top int, color, label string) string {
	return fmt.Sprintf("%s `%3d` %s", bar(value, top, color), value, label)
}

// StatsPanel builds the message of /moderacion estadisticas.
func (m *Manager) StatsPanel(guild string, days int) ([]discordgo.MessageComponent, error) {
	cases, err := m.ListCases(guild, "", false)
	if err != nil {
		return nil, err
	}
	images, links := m.savedScams(guild)
	return statsPanel(cases, days, images, links, time.Now()), nil
}

// savedScams counts what this server added to the common list.
func (m *Manager) savedScams(guild string) (images, links int) {
	if scanner, ok := m.Scanner.(*CLIPScanner); ok && scanner != nil {
		scanner.mu.RLock()
		images = len(scanner.guildImages[guild])
		scanner.mu.RUnlock()
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return images, len(m.scamLinks[guild])
}

func statsPanel(cases []Case, days, images, links int, now time.Time) []discordgo.MessageComponent {
	rows := days
	for _, p := range statsPeriods {
		if p.days == days {
			rows = p.rows
		}
	}
	s := countCases(cases, days, rows, now)
	var parts []discordgo.MessageComponent
	section := func(lines ...string) {
		if len(parts) > 0 {
			parts = append(parts, discordgo.Separator{})
		}
		parts = append(parts, discordgo.TextDisplay{Content: strings.Join(lines, "\n")})
	}

	trend := ""
	switch diff := s.scams - s.before; {
	case s.before == 0:
	case diff == 0:
		trend = " · igual que en el periodo anterior"
	case diff > 0:
		trend = fmt.Sprintf(" · %d más que en el periodo anterior", diff)
	default:
		trend = fmt.Sprintf(" · %d menos que en el periodo anterior", -diff)
	}
	section(
		fmt.Sprintf("**%s Estadísticas · últimos %d días**", Emoji("stats_blue"), days),
		"# "+plural(s.scams, "estafa frenada", "estafas frenadas"),
		"-# "+plural(s.members, "cuenta sancionada", "cuentas sancionadas")+trend,
	)
	if s.scams > 0 {
		title := "**Estafas por día**"
		if rows < days {
			title = fmt.Sprintf("**Estafas cada %d días**", days/rows)
		}
		top, width := 0, 0
		for _, r := range s.rows {
			top, width = max(top, r.n), max(width, utf8.RuneCountInString(r.label(now)))
		}
		chart := []string{title}
		for _, r := range slices.Backward(s.rows) { // the most recent first
			chart = append(chart, fmt.Sprintf("`%-*s` %s **%d**", width, r.label(now), bar(r.n, top, "red"), r.n))
		}
		section(chart...)
	}
	if top := slices.Max(s.kinds); top > 0 {
		rows := []string{"**Qué se detectó**"}
		for i, kind := range statsKinds {
			rows = append(rows, statsRow(s.kinds[i], top, kind.color, kind.label))
		}
		section(rows...)
		section(
			"**Qué hizo el bot**",
			fmt.Sprintf("%s `%3d` mensajes borrados", Emoji("trash_red"), s.removed),
			fmt.Sprintf("%s `%3d` aislamientos", Emoji("mute_red"), s.timeouts),
			fmt.Sprintf("%s `%3d` expulsiones", Emoji("kick_red"), s.kicks),
		)
	}
	if len(s.channels) > 0 {
		rows := []string{"**Canales con más sanciones**"}
		for _, c := range s.channels {
			rows = append(rows, statsRow(c.n, s.channels[0].n, "blue", "<#"+c.id+">"))
		}
		section(rows...)
	}
	team := []string{"**Revisión del equipo**"}
	if total := s.reviewed + s.pending; total > 0 {
		team = append(team, statsRow(s.reviewed, total, "green", "resueltos"), statsRow(s.pending, total, "yellow", "pendientes"))
	}
	team = append(team,
		"-# "+plural(s.falseAlarms, "sanción marcada", "sanciones marcadas")+" como «no es estafa»",
		"-# Lista de este servidor: "+plural(images, "imagen", "imágenes")+" y "+plural(links, "enlace", "enlaces"))
	section(team...)

	var buttons []discordgo.MessageComponent
	for _, p := range statsPeriods {
		b := discordgo.Button{Label: fmt.Sprintf("%d días", p.days), Style: discordgo.SecondaryButton, CustomID: fmt.Sprintf("%s%d", statsButtonID, p.days)}
		if p.days == days {
			b.Style, b.Disabled = discordgo.PrimaryButton, true
		}
		buttons = append(buttons, b)
	}
	parts = append(parts, discordgo.ActionsRow{Components: buttons})
	color := ColorInfo
	return []discordgo.MessageComponent{discordgo.Container{AccentColor: &color, Components: parts}}
}
