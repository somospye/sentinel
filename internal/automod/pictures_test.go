package automod

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestPictureFallsBackToTheReducedCopy(t *testing.T) {
	frame := image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White})
	var animation bytes.Buffer
	if err := gif.EncodeAll(&animation, &gif.GIF{Image: []*image.Paletted{frame, frame}, Delay: []int{1, 1}}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(animation.Bytes()) }))
	defer server.Close()
	f := newSpreadFixture(t)
	good, broken := f.url+"/10/5", f.url+"/rota"

	if img, partial, err := (picture{url: broken, preview: good}).open(); err != nil || partial != nil || img.Bounds().Dx() != 10 {
		t.Errorf("copia reducida: %v %v", partial, err)
	}
	if _, partial, err := (picture{url: server.URL, preview: good}).open(); err != nil || partial == nil {
		t.Errorf("de una animación solo se ve una parte: %v %v", partial, err)
	}
	for _, p := range []picture{{url: broken}, {url: broken, preview: broken}} {
		if _, _, err := p.open(); err == nil {
			t.Errorf("%+v no se puede abrir", p)
		}
	}
}

func TestPreviewOnlyComesFromDiscord(t *testing.T) {
	got := previewURL("https://media.discordapp.net/attachments/1/2/a.heic?ex=1", 4000, 2000)
	for _, want := range []string{"ex=1", "format=jpeg", "width=1280", "height=640"} {
		if !strings.Contains(got, want) {
			t.Errorf("falta %s en %s", want, got)
		}
	}
	for _, bad := range []string{"", "https://media.discordapp.net.example/a", "http://media.discordapp.net/a", "https://user@media.discordapp.net/a"} {
		if got := previewURL(bad, 10, 10); got != "" {
			t.Errorf("%q: %s", bad, got)
		}
	}
	msg := &discordgo.Message{
		Attachments: []*discordgo.MessageAttachment{{ContentType: "image/png", URL: "https://cdn.discordapp.com/a.png"}, {ContentType: "video/mp4"}},
		Embeds: []*discordgo.MessageEmbed{
			{Type: discordgo.EmbedTypeImage, Thumbnail: &discordgo.MessageEmbedThumbnail{URL: "https://otro.example/a.png", ProxyURL: "https://images-ext-1.discordapp.net/external/a", Width: 9, Height: 9}},
			{Type: discordgo.EmbedTypeImage, Thumbnail: &discordgo.MessageEmbedThumbnail{URL: "https://otro.example/b.png", ProxyURL: "https://otro.example/b.png"}},
			{Type: discordgo.EmbedTypeImage}, nil,
		},
	}
	if got := picturesOf(msg); len(got) != 2 || got[0].linked || !got[1].linked || got[1].url != "https://images-ext-1.discordapp.net/external/a" {
		t.Errorf("imágenes: %+v", got)
	}
}

func TestDiscordLabelHelpsWhenTheImageCannotBeOpened(t *testing.T) {
	for _, tc := range []struct {
		cfg   Config
		flags discordgo.MessageAttachmentFlags
		want  string
	}{
		{Config{LogChannelID: "staff", NSFWDetection: true}, flagExplicit, "SEXUAL · marcado por Discord"},
		{Config{LogChannelID: "staff", GoreDetection: true, NSFWDetection: true}, flagGore | flagExplicit, "GORE · marcado por Discord"},
		{Config{LogChannelID: "staff"}, flagExplicit | flagGore | flagSelfHarm, "ERROR · análisis incompleto: " + imageUnseen + "no se pudo descargar o está dañada"},
	} {
		f := newSpreadFixture(t)
		cfg := tc.cfg
		f.m.GuildConfig["2"] = &cfg
		images := f.pictures(10, 1)
		images[0].URL, images[0].Flags = "http://127.0.0.1:0/rota", tc.flags
		f.post("1", "11", "", images)
		f.unpunished()
		if list := f.pending(); len(list) != 1 || list[0].Reason != tc.want {
			t.Errorf("revisión: %+v; se esperaba %q", list, tc.want)
		}
	}
}
