package automod

import (
	"bytes"
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/bwmarrin/discordgo"
)

// Accent colour of each kind of message.
const (
	ColorDanger  = 0xe74c3c
	ColorWarning = 0xe67e22
	ColorReview  = 0xf1c40f
	ColorSuccess = 0x2ecc71
	ColorInfo    = 0x5865f2
)

const (
	maxCardText = 3900 // Discord allows 4,000 characters per message
	maxEvidence = 4    // pictures per notice: what this scam usually sends
)

// Card is a small message inside a Components V2 container: a title with one
// icon, one or two lines of text and the secondary data in small print.
type Card struct {
	Color   int
	Icon    string // name in emojiFallback
	Title   string
	Body    string
	Small   string
	Images  [][]byte // JPEG
	Spoiler bool
	Buttons []discordgo.MessageComponent
}

func (c Card) text() string {
	lines := []string{"**" + Emoji(tinted(c.Icon, c.Color)) + " " + c.Title + "**"}
	if c.Body != "" {
		lines = append(lines, c.Body)
	}
	for _, line := range strings.Split(c.Small, "\n") {
		if line != "" {
			lines = append(lines, "-# "+line)
		}
	}
	text := []rune(strings.Join(lines, "\n"))
	if len(text) > maxCardText {
		return string(text[:maxCardText-1]) + "…"
	}
	return string(text)
}

// Message builds a new payload every time, because sending consumes the file.
// Nobody is notified by the mentions it contains.
func (c Card) Message() *discordgo.MessageSend {
	data := &discordgo.MessageSend{Flags: discordgo.MessageFlagsIsComponentsV2, AllowedMentions: &discordgo.MessageAllowedMentions{}}
	parts := []discordgo.MessageComponent{discordgo.TextDisplay{Content: c.text()}}
	var gallery []discordgo.MediaGalleryItem
	for _, picture := range c.Images {
		if len(picture) == 0 || len(gallery) == maxEvidence {
			continue
		}
		name := "evidence.jpg"
		if n := len(gallery); n > 0 {
			name = fmt.Sprintf("evidence-%d.jpg", n+1)
		}
		gallery = append(gallery, discordgo.MediaGalleryItem{Media: discordgo.UnfurledMediaItem{URL: "attachment://" + name}, Spoiler: c.Spoiler})
		data.Files = append(data.Files, &discordgo.File{Name: name, ContentType: "image/jpeg", Reader: bytes.NewReader(picture)})
	}
	if len(gallery) > 0 {
		parts = append(parts, discordgo.MediaGallery{Items: gallery})
	}
	if len(c.Buttons) > 0 {
		parts = append(parts, discordgo.ActionsRow{Components: c.Buttons})
	}
	color := c.Color
	data.Components = []discordgo.MessageComponent{discordgo.Container{AccentColor: &color, Components: parts}}
	return data
}

// JumpButton opens the original message.
func JumpButton(guild, channel, message string) discordgo.MessageComponent {
	return discordgo.Button{Label: "Ir al mensaje", Style: discordgo.LinkButton, Emoji: ButtonEmoji("message"), URL: "https://discord.com/channels/" + guild + "/" + channel + "/" + message}
}

func caseButton(id string, style discordgo.ButtonStyle) discordgo.MessageComponent {
	return discordgo.Button{Label: "Ver caso", Style: style, CustomID: "case:view:" + id}
}

// Staff decides whether a sanctioned campaign joins the list of known scams.
const (
	saveScamID = "scam:save:"
	notScamID  = "scam:clear:"
)

func scamButtons(id string) []discordgo.MessageComponent {
	return []discordgo.MessageComponent{
		discordgo.Button{Label: "Guardar como estafa", Style: discordgo.DangerButton, CustomID: saveScamID + id},
		discordgo.Button{Label: "No es estafa", Style: discordgo.SecondaryButton, CustomID: notScamID + id},
	}
}

func discordMedia(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.User == nil && (u.Host == "cdn.discordapp.com" || strings.HasSuffix(u.Host, ".discordapp.net"))
}

// NoticePictures returns the pictures shown by a notice of this bot. Discord
// does not list them as attachments when a component displays them.
func NoticePictures(parts []discordgo.MessageComponent) []string {
	var out []string
	for _, part := range parts {
		switch c := part.(type) {
		case *discordgo.Container:
			out = append(out, NoticePictures(c.Components)...)
		case *discordgo.MediaGallery:
			for _, item := range c.Items {
				if discordMedia(item.Media.URL) {
					out = append(out, item.Media.URL)
				}
			}
		}
	}
	return out
}

// DecidedNotice is the same notice without the scam buttons and with the
// decision in small print. It returns nil if the message is not a notice.
func DecidedNotice(parts []discordgo.MessageComponent, decision string) []discordgo.MessageComponent {
	if len(parts) != 1 {
		return nil
	}
	box, ok := parts[0].(*discordgo.Container)
	if !ok {
		return nil
	}
	out := discordgo.Container{AccentColor: box.AccentColor, Spoiler: box.Spoiler}
	for _, part := range box.Components {
		switch c := part.(type) {
		case *discordgo.TextDisplay:
			out.Components = append(out.Components, discordgo.TextDisplay{Content: c.Content + "\n-# " + decision})
		case *discordgo.MediaGallery:
			gallery := discordgo.MediaGallery{}
			for _, item := range c.Items {
				if u, err := url.Parse(item.Media.URL); err == nil && discordMedia(item.Media.URL) {
					item.Media.URL = "attachment://" + path.Base(u.Path) // the file stays in the message
				}
				gallery.Items = append(gallery.Items, item)
			}
			out.Components = append(out.Components, gallery)
		case *discordgo.ActionsRow:
			row := discordgo.ActionsRow{}
			for _, item := range c.Components {
				if b, ok := item.(*discordgo.Button); ok && (strings.HasPrefix(b.CustomID, saveScamID) || strings.HasPrefix(b.CustomID, notScamID)) {
					continue
				}
				row.Components = append(row.Components, item)
			}
			if len(row.Components) > 0 {
				out.Components = append(out.Components, row)
			}
		default:
			out.Components = append(out.Components, part)
		}
	}
	return []discordgo.MessageComponent{out}
}

func capitalized(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return strings.ToUpper(string(r[0])) + string(r[1:])
}
