package automod

import (
	"errors"
	"fmt"
	"image"
	"net/url"
	"slices"
	"strings"

	"github.com/bwmarrin/discordgo"
)

// picture is an image to analyse. preview is the small JPEG that Discord makes
// of it, for the files that are too large or in a format we cannot decode.
type picture struct {
	url, preview string
	linked       bool // shown by a link, not attached
}

// open returns what can be seen. partial explains what is missing, such as the
// rest of an animation.
func (p picture) open() (img image.Image, partial, err error) {
	if img, err = DownloadImage(p.url); err == nil || p.preview == "" {
		return img, nil, err
	}
	small, failed := DownloadImage(p.preview)
	if failed != nil {
		return nil, nil, err
	}
	if errors.Is(err, errImageAnimated) {
		partial = err
	}
	return small, partial, nil
}

// previewURL asks Discord's own media proxy for a reduced copy.
func previewURL(proxy string, width, height int) string {
	if !discordMedia(proxy) || width <= 0 || height <= 0 {
		return ""
	}
	u, err := url.Parse(proxy)
	if err != nil || !strings.HasSuffix(u.Host, ".discordapp.net") {
		return ""
	}
	w, h := fitSize(image.Rect(0, 0, width, height), evidenceSide)
	query := u.Query()
	query.Set("format", "jpeg")
	query.Set("width", fmt.Sprint(w))
	query.Set("height", fmt.Sprint(h))
	u.RawQuery = query.Encode()
	return u.String()
}

// picturesOf returns the attached images and the ones that a link displays.
// The latter are read from Discord's proxy, never from the linked site.
func picturesOf(msg *discordgo.Message) []picture {
	var out []picture
	for _, a := range msg.Attachments {
		if isImageAttachment(a) {
			out = append(out, picture{url: a.URL, preview: previewURL(a.ProxyURL, a.Width, a.Height)})
		}
	}
	for _, e := range msg.Embeds {
		if e != nil && e.Type == discordgo.EmbedTypeImage && e.Thumbnail != nil && discordMedia(e.Thumbnail.ProxyURL) && len(out) < 10 {
			t := e.Thumbnail
			out = append(out, picture{url: t.ProxyURL, preview: previewURL(t.ProxyURL, t.Width, t.Height), linked: true})
		}
	}
	return out
}

// withForwarded adds what a forwarded message shows, which Discord sends apart.
func withForwarded(msg *discordgo.Message) (*discordgo.Message, bool) {
	if len(msg.MessageSnapshots) == 0 {
		return msg, false
	}
	out := *msg
	for _, snapshot := range msg.MessageSnapshots {
		if original := snapshot.Message; original != nil {
			out.Content = strings.TrimSpace(out.Content + "\n" + original.Content)
			out.Attachments = append(slices.Clip(out.Attachments), original.Attachments...)
			out.Embeds = append(slices.Clip(out.Embeds), original.Embeds...)
		}
	}
	return &out, true
}

// discordgo does not define these attachment flags.
const (
	flagExplicit discordgo.MessageAttachmentFlags = 1 << 4
	flagGore     discordgo.MessageAttachmentFlags = 1 << 6
	flagSelfHarm discordgo.MessageAttachmentFlags = 1 << 7
)

// discordLabel is the opinion of Discord's own scanner, useful when the bot
// cannot open the file. It follows the categories enabled in the server.
func discordLabel(cfg Config, attachments []*discordgo.MessageAttachment) string {
	label := ""
	for _, a := range attachments {
		switch {
		case a == nil:
		case cfg.GoreDetection && a.Flags&flagGore != 0:
			return "GORE · marcado por Discord"
		case cfg.NSFWDetection && a.Flags&flagExplicit != 0:
			label = "SEXUAL · marcado por Discord"
		case cfg.SensitiveDetection && a.Flags&flagSelfHarm != 0 && label == "":
			label = "SENSIBLE · marcado por Discord"
		}
	}
	return label
}
