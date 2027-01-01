package automod

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

// walk visits every component of a message, also the nested ones.
func walk(parts []discordgo.MessageComponent, visit func(discordgo.MessageComponent)) {
	for _, part := range parts {
		visit(part)
		switch c := part.(type) {
		case discordgo.Container:
			walk(c.Components, visit)
		case discordgo.Section:
			walk(append(c.Components, c.Accessory), visit)
		case discordgo.ActionsRow:
			walk(c.Components, visit)
		}
	}
}

func noticeText(data *discordgo.MessageSend) string {
	var out []string
	if data != nil {
		walk(data.Components, func(c discordgo.MessageComponent) {
			if text, ok := c.(discordgo.TextDisplay); ok {
				out = append(out, text.Content)
			}
		})
	}
	return strings.Join(out, "\n")
}

func noticeImages(data *discordgo.MessageSend) []discordgo.MediaGalleryItem {
	var out []discordgo.MediaGalleryItem
	if data != nil {
		walk(data.Components, func(c discordgo.MessageComponent) {
			if gallery, ok := c.(discordgo.MediaGallery); ok {
				out = append(out, gallery.Items...)
			}
		})
	}
	return out
}

func noticeButtons(data *discordgo.MessageSend) []discordgo.Button {
	var out []discordgo.Button
	if data != nil {
		walk(data.Components, func(c discordgo.MessageComponent) {
			if button, ok := c.(discordgo.Button); ok {
				out = append(out, button)
			}
		})
	}
	return out
}

func TestCardFollowsTheComponentsV2Rules(t *testing.T) {
	card := Card{Color: ColorDanger, Icon: "mute", Title: "Contenido NSFW", Body: "<@4> · Mensaje eliminado", Small: "uno\n\ndos", Images: [][]byte{[]byte("uno"), nil, []byte("dos")}, Spoiler: true,
		Buttons: []discordgo.MessageComponent{caseButton("1", discordgo.SecondaryButton), JumpButton("2", "3", "1")}}
	data := card.Message()
	if data.Flags&discordgo.MessageFlagsIsComponentsV2 == 0 || data.Content != "" || len(data.Embeds) != 0 {
		t.Fatalf("Discord rechaza contenido o embeds junto a Components V2: %+v", data)
	}
	if data.AllowedMentions == nil || len(data.AllowedMentions.Parse) != 0 {
		t.Fatal("un aviso no debe notificar a nadie")
	}
	if want := "**🔇 Contenido NSFW**\n<@4> · Mensaje eliminado\n-# uno\n-# dos"; noticeText(data) != want {
		t.Fatalf("texto: %q", noticeText(data))
	}
	if images := noticeImages(data); len(images) != 2 || images[0].Media.URL != "attachment://evidence.jpg" || images[1].Media.URL != "attachment://evidence-2.jpg" || !images[0].Spoiler || len(data.Files) != 2 {
		t.Fatalf("evidencia: %+v, archivos=%d", images, len(data.Files))
	}
	buttons := noticeButtons(data)
	if len(buttons) != 2 || buttons[1].URL != "https://discord.com/channels/2/3/1" || buttons[1].Emoji == nil || buttons[1].Emoji.Name != "💬" {
		t.Fatalf("botones: %+v", buttons)
	}
	if _, err := json.Marshal(data.Components); err != nil {
		t.Fatal(err)
	}

	card.Buttons, card.Images = card.Buttons[:1], nil
	single := card.Message()
	box, ok := single.Components[0].(discordgo.Container)
	if !ok || len(box.Components) != 2 || box.Components[1].Type() != discordgo.ActionsRowComponent || len(single.Files) != 0 {
		t.Fatalf("los botones van siempre debajo del texto: %+v", single.Components)
	}

	card.Body = strings.Repeat("ñ", 5000)
	if n := len([]rune(noticeText(card.Message()))); n > 4000 {
		t.Fatalf("texto de %d caracteres", n)
	}
}

// received is a notice as Discord returns it: pointers and hosted pictures.
func received(t *testing.T, data *discordgo.MessageSend) []discordgo.MessageComponent {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"components": data.Components})
	if err != nil {
		t.Fatal(err)
	}
	var msg discordgo.Message
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(raw), "attachment://", "https://cdn.discordapp.com/attachments/1/2/")), &msg); err != nil {
		t.Fatal(err)
	}
	return msg.Components
}

func TestDecidedNoticeKeepsPicturesAndDropsTheQuestion(t *testing.T) {
	card := Card{Color: ColorDanger, Icon: "mute", Title: repeatedImageReason, Small: "uno", Images: [][]byte{[]byte("a"), []byte("b")}, Spoiler: true,
		Buttons: append(scamButtons("1"), caseButton("1", discordgo.SecondaryButton))}
	parts := received(t, card.Message())
	if got := NoticePictures(parts); len(got) != 2 || got[1] != "https://cdn.discordapp.com/attachments/1/2/evidence-2.jpg" {
		t.Fatalf("imágenes del aviso: %v", got)
	}
	data := &discordgo.MessageSend{Components: DecidedNotice(parts, "Guardado como estafa por <@3>")}
	if text := noticeText(data); !strings.HasSuffix(text, "-# uno\n-# Guardado como estafa por <@3>") {
		t.Fatalf("texto: %q", text)
	}
	if images := noticeImages(data); len(images) != 2 || images[1].Media.URL != "attachment://evidence-2.jpg" || !images[1].Spoiler {
		t.Fatalf("galería: %+v", images)
	}
	var left []string
	walk(data.Components, func(c discordgo.MessageComponent) {
		if b, ok := c.(*discordgo.Button); ok {
			left = append(left, b.CustomID)
		}
	})
	if len(left) != 1 || left[0] != "case:view:1" {
		t.Fatalf("botones: %v", left)
	}
	if _, err := json.Marshal(data.Components); err != nil {
		t.Fatal(err)
	}
	if DecidedNotice(nil, "") != nil || len(NoticePictures([]discordgo.MessageComponent{&discordgo.MediaGallery{Items: []discordgo.MediaGalleryItem{{Media: discordgo.UnfurledMediaItem{URL: "https://cdn.discordapp.com.example/a.jpg"}}}}})) != 0 {
		t.Fatal("solo se aceptan avisos e imágenes de Discord")
	}
}

func TestUnreadableImageAlertExplainsWhatToDo(t *testing.T) {
	m := coverageManager(t)
	m.GuildConfig["2"].LogChannelID = "staff"
	s := &actionSession{}
	m.alert(s, coverageMessage(""), imageFailure(errImageBytes))
	text := noticeText(s.notice)
	for _, want := range []string{"No pude ver una imagen", "pesa más de 10 MB", "Por esto no hay sanción", "/add-scam"} {
		if !strings.Contains(text, want) {
			t.Errorf("falta %q en %q", want, text)
		}
	}
}

func TestReviewAndAlertLinkToTheMessage(t *testing.T) {
	m := coverageManager(t)
	m.GuildConfig["2"].LogChannelID = "staff"
	s := &actionSession{}
	msg := coverageMessage("")
	m.alert(s, msg, "capacidad agotada")
	if text := noticeText(s.notice); !strings.Contains(text, "Aviso de moderación") || !strings.Contains(text, "Capacidad agotada") || !strings.Contains(text, "<#3>") {
		t.Fatalf("aviso: %q", text)
	}
	if b := noticeButtons(s.notice); len(b) != 1 || b[0].URL != "https://discord.com/channels/2/3/1" {
		t.Fatalf("botones del aviso: %+v", b)
	}
	m.review(s, msg, baitReason, true)
	if text := noticeText(s.notice); !strings.Contains(text, baitReason) || !strings.Contains(text, "<@4>") || !strings.Contains(text, "`1`") {
		t.Fatalf("revisión: %q", text)
	}
	if b := noticeButtons(s.notice); len(b) != 2 || b[0].CustomID != "case:view:1" || b[1].URL == "" {
		t.Fatalf("botones de la revisión: %+v", b)
	}
}

func TestPurgeNoticeIsShortOnlyWhenComplete(t *testing.T) {
	complete := PurgeResult{ChannelsExamined: 14, MessagesExamined: 1212, MemberMessages: 3, DeletesConfirmed: 3}
	if got := complete.notice(); got != "Purga completada: 3 mensajes del miembro borrados tras revisar 14 canales" {
		t.Errorf("purga completa: %q", got)
	}
	for _, partial := range []PurgeResult{{ChannelListUnavailable: true}, {ChannelsUnchecked: 1}, {DeletesUnconfirmed: 1}} {
		if got := partial.notice(); got != partial.Summary() {
			t.Errorf("una purga incompleta debe dar el detalle: %q", got)
		}
	}
}

type evidenceRejectingSession struct{ spreadSession }

func (s *evidenceRejectingSession) ChannelMessageSendComplex(channel string, data *discordgo.MessageSend, options ...discordgo.RequestOption) (*discordgo.Message, error) {
	_, _ = s.spreadSession.ChannelMessageSendComplex(channel, data, options...)
	if len(data.Files) > 0 {
		return nil, &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusForbidden}}
	}
	return nil, nil
}

func TestNoticeIsSentWithoutEvidenceIfFilesAreForbidden(t *testing.T) {
	m := coverageManager(t)
	m.GuildConfig["2"].LogChannelID = "staff"
	s := &evidenceRejectingSession{}
	m.KickAndPurge(s, coverageMessage(""), ScamImageReason, []byte("jpeg"))
	if len(s.notices) != 2 || len(s.notices[1].Files) != 0 || len(noticeImages(s.notices[1])) != 0 || !strings.Contains(noticeText(s.notices[1]), ScamImageReason) {
		t.Fatalf("avisos: %d", len(s.notices))
	}
}

type emojiFixture struct {
	current []*discordgo.Emoji
	created []string
	fail    string
}

func (f *emojiFixture) ApplicationEmojis(string, ...discordgo.RequestOption) ([]*discordgo.Emoji, error) {
	return f.current, nil
}
func (f *emojiFixture) ApplicationEmojiCreate(_ string, data *discordgo.EmojiParams, _ ...discordgo.RequestOption) (*discordgo.Emoji, error) {
	if data.Name == f.fail {
		return nil, errors.New("rechazado")
	}
	if !strings.HasPrefix(data.Image, "data:image/png;base64,") {
		return nil, errors.New("formato")
	}
	f.created = append(f.created, data.Name)
	return &discordgo.Emoji{ID: "9" + data.Name, Name: data.Name}, nil
}

func TestSyncEmojisUploadsOnlyMissingIcons(t *testing.T) {
	t.Cleanup(func() { emojiIDs.ids = nil })
	dir := t.TempDir()
	for _, name := range []string{"message", "kick_red", "mute_red", "desconocido"} {
		if err := os.WriteFile(filepath.Join(dir, name+".png"), []byte("png"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	api := &emojiFixture{current: []*discordgo.Emoji{{ID: "7", Name: "kick_red"}, {ID: "8", Name: "ajeno"}}, fail: "mute_red"}
	if err := SyncEmojis(api, "app", dir); err == nil || !strings.Contains(err.Error(), "mute_red") {
		t.Fatalf("el icono rechazado debe informarse: %v", err)
	}
	if len(api.created) != 1 || api.created[0] != "message" {
		t.Fatalf("subidos: %v", api.created)
	}
	if Emoji("kick_red") != "<:kick_red:7>" || Emoji("message") != "<:message:9message>" || Emoji("mute_red") != "🔇" {
		t.Fatalf("iconos: %s %s %s", Emoji("kick_red"), Emoji("message"), Emoji("mute_red"))
	}
	if b := ButtonEmoji("kick_red"); b.ID != "7" || b.Name != "kick_red" {
		t.Fatalf("botón: %+v", b)
	}
	if text := (Card{Color: ColorDanger, Icon: "kick", Title: "Spam"}).text(); text != "**<:kick_red:7> Spam**" {
		t.Fatalf("el icono lleva el color de la tarjeta: %q", text)
	}
}

// Every icon exists in the colour of the cards that use it.
func TestEveryIconHasAFileAndAFallback(t *testing.T) {
	names := []string{"message", tinted("warn", ColorWarning), tinted("report", ColorReview), tinted("success", ColorInfo)}
	for _, icon := range []string{"scam", "kick", "mute", "trash", "warn", "mod", "channel"} {
		names = append(names, tinted(icon, ColorDanger))
	}
	for _, color := range []int{ColorSuccess, ColorInfo} {
		names = append(names, tinted("mod", color), tinted("channel", color))
	}
	for _, name := range names {
		if info, err := os.Stat(filepath.Join("../..", EmojiDir, name+".png")); err != nil || info.Size() > 256<<10 || fallback(name) == "" {
			t.Errorf("%s: %v", name, err)
		}
	}
}
