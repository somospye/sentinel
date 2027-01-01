package automod

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"golang.org/x/image/draw"
)

func init() { campaignSettle = 0 }

// spreadSession records every Discord call; image jobs use it from other goroutines.
type spreadSession struct {
	BotSession
	mu         sync.Mutex
	removed    []string
	timeouts   []time.Time
	kicks      int
	notices    []*discordgo.MessageSend
	deleteErr  map[string]error
	timeoutErr error
}

func (s *spreadSession) ChannelMessageDelete(_, id string, _ ...discordgo.RequestOption) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removed = append(s.removed, id)
	return s.deleteErr[id]
}
func (s *spreadSession) GuildMemberTimeout(_, _ string, until *time.Time, _ ...discordgo.RequestOption) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.timeouts = append(s.timeouts, *until)
	return s.timeoutErr
}
func (s *spreadSession) GuildMemberDelete(_, _ string, _ ...discordgo.RequestOption) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kicks++
	return nil
}
func (s *spreadSession) GuildChannels(string, ...discordgo.RequestOption) ([]*discordgo.Channel, error) {
	return nil, nil
}
func (s *spreadSession) ChannelMessageSendComplex(_ string, data *discordgo.MessageSend, _ ...discordgo.RequestOption) (*discordgo.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notices = append(s.notices, data)
	return nil, nil
}

type spreadFixture struct {
	t   *testing.T
	m   *Manager
	s   *spreadSession
	url string
}

// Image URLs are /width/height. fixtureScanner reports width 2 as known scam.
func newSpreadFixture(t *testing.T) *spreadFixture {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var width, height int
		if _, err := fmt.Sscanf(r.URL.Path, "/%d/%d", &width, &height); err != nil {
			http.NotFound(w, r)
			return
		}
		_ = png.Encode(w, image.NewGray(image.Rect(0, 0, width, height)))
	}))
	t.Cleanup(server.Close)
	m := &Manager{
		Scanner: fixtureScanner{}, cases: NewCaseStore(t.TempDir()),
		GuildConfig:    map[string]*Config{"2": {LogChannelID: "staff"}},
		messageHistory: make(map[string][]messageEntry),
	}
	return &spreadFixture{t: t, m: m, s: &spreadSession{}, url: server.URL}
}

// pictures returns n different images; distinct widths never match each other.
func (f *spreadFixture) pictures(firstWidth, n int) []*discordgo.MessageAttachment {
	out := []*discordgo.MessageAttachment{}
	for i := range n {
		out = append(out, &discordgo.MessageAttachment{ID: fmt.Sprint(i), ContentType: "image/png", URL: fmt.Sprintf("%s/%d/5", f.url, firstWidth+i)})
	}
	return out
}
func spreadMessage(id, channel, content string, images []*discordgo.MessageAttachment) *discordgo.Message {
	return &discordgo.Message{ID: id, GuildID: "2", ChannelID: channel, Content: content, Author: &discordgo.User{ID: "4"}, Attachments: images}
}

// post forgets the 5-second flood history: these tests are about slower posts.
func (f *spreadFixture) post(id, channel, content string, images []*discordgo.MessageAttachment) {
	f.m.mu.Lock()
	f.m.messageHistory = make(map[string][]messageEntry)
	f.m.mu.Unlock()
	f.m.AnalyzeMessage(f.s, &discordgo.MessageCreate{Message: spreadMessage(id, channel, content, images)})
}
func (f *spreadFixture) edit(id, channel, content string, images []*discordgo.MessageAttachment) {
	msg := spreadMessage(id, channel, content, images)
	now := time.Now()
	msg.EditedTimestamp = &now
	f.m.AnalyzeMessageEdit(f.s, &discordgo.MessageUpdate{Message: msg})
}
func (f *spreadFixture) wait() { f.m.imageJobs.active.Wait() }
func (f *spreadFixture) unpunished() {
	f.t.Helper()
	f.wait()
	if len(f.s.removed) != 0 || len(f.s.timeouts) != 0 || f.s.kicks != 0 {
		f.t.Fatalf("un usuario normal fue sancionado: borrados=%v aislamientos=%d expulsiones=%d", f.s.removed, len(f.s.timeouts), f.s.kicks)
	}
}
func (f *spreadFixture) pending() []Case {
	f.t.Helper()
	list, err := f.m.ListCases("2", "", true)
	if err != nil {
		f.t.Fatal(err)
	}
	return list
}

func TestDotEditedIntoFourImagesInSeveralChannelsIsStopped(t *testing.T) {
	for _, waitForScan := range []bool{true, false} {
		t.Run(fmt.Sprintf("espera_al_analisis_%t", waitForScan), func(t *testing.T) {
			f := newSpreadFixture(t)
			f.post("9", "11", "Hola, ¿alguien me ayuda con un proyecto de Go?", nil)
			f.post("1", "11", ".", nil)
			f.post("2", "12", ".", nil)
			f.post("3", "13", "..", nil)
			if len(f.s.removed)+len(f.s.timeouts)+f.s.kicks != 0 {
				t.Fatal("un punto sin editar no basta para sancionar")
			}

			f.edit("1", "11", ".", f.pictures(10, 4))
			if waitForScan {
				f.wait()
			}
			if len(f.s.timeouts) != 0 {
				t.Fatal("una sola edición no debe sancionar")
			}
			f.edit("2", "12", "", f.pictures(20, 4))
			f.wait()

			slices.Sort(f.s.removed)
			if !slices.Equal(f.s.removed, []string{"1", "2", "3"}) {
				t.Fatalf("mensajes borrados: %v; se esperaban los dos editados y el punto restante", f.s.removed)
			}
			if len(f.s.timeouts) != 1 || f.s.kicks != 0 {
				t.Fatalf("aislamientos=%d expulsiones=%d", len(f.s.timeouts), f.s.kicks)
			}
			if left := time.Until(f.s.timeouts[0]); left < 6*24*time.Hour || left > 8*24*time.Hour {
				t.Fatalf("duración del aislamiento: %v", left)
			}
			c, err := f.m.GetCase("2", "2")
			if err != nil || c.Status != "closed" || c.Reason != campaignReason || c.Deletion != Applied || c.Timeout != Applied {
				t.Fatalf("caso de la campaña: %+v (err=%v)", c, err)
			}
			if !strings.Contains(c.Result, "3 de 3 mensajes eliminados en 3 canales") {
				t.Fatalf("resultado: %q", c.Result)
			}
			if left := f.pending(); len(left) != 0 {
				t.Fatalf("quedaron casos abiertos de la misma campaña: %+v", left)
			}
			notice := f.notice(campaignReason)
			if images := noticeImages(notice); len(images) != 4 || !images[0].Spoiler || images[3].Media.URL != "attachment://evidence-4.jpg" {
				t.Fatalf("el aviso debe mostrar las cuatro imágenes: %+v", images)
			}
			if got := buttonIDs(notice); !slices.Equal(got, []string{"scam:save:2", "scam:clear:2", "case:view:2"}) {
				t.Fatalf("botones: %v", got)
			}

			// A late edit event for a message that is already gone changes nothing.
			sent := len(f.s.notices)
			f.edit("3", "13", "..", f.pictures(30, 4))
			f.wait()
			if len(f.s.removed) != 3 || len(f.s.timeouts) != 1 || len(f.s.notices) != sent {
				t.Fatalf("la campaña se repitió: borrados=%v aislamientos=%d avisos=%d", f.s.removed, len(f.s.timeouts), len(f.s.notices))
			}
		})
	}
}

// notice finds the card of a case; reviews of earlier copies may also be there.
func (f *spreadFixture) notice(reason string) *discordgo.MessageSend {
	f.t.Helper()
	f.wait()
	for _, data := range f.s.notices {
		if strings.Contains(noticeText(data), "**🔇 "+reason) {
			return data
		}
	}
	f.t.Fatalf("no hay aviso de %q", reason)
	return nil
}

func buttonIDs(data *discordgo.MessageSend) []string {
	var out []string
	for _, b := range noticeButtons(data) {
		out = append(out, b.CustomID+b.URL)
	}
	return out
}

func TestDotEditedInTwoChannelsOnlyAsksForReview(t *testing.T) {
	f := newSpreadFixture(t)
	for i, channel := range []string{"11", "12"} {
		id := fmt.Sprint(i + 1)
		f.post(id, channel, ".", nil)
		f.edit(id, channel, ".", f.pictures(10*(i+1), 4))
	}
	f.unpunished()
	if list := f.pending(); len(list) != 2 || list[0].Reason != baitReason || list[1].Reason != baitReason {
		t.Fatalf("revisiones: %+v", list)
	}
}

func TestDotEditedIntoLinksInSeveralChannelsIsStopped(t *testing.T) {
	f := newSpreadFixture(t)
	for i, channel := range []string{"11", "12", "13"} {
		f.post(fmt.Sprint(i+1), channel, ".", nil)
	}
	f.edit("1", "11", "https://uno.example/a <https://dos.example/b>", nil)
	f.edit("2", "12", "[premio](https://tres.example/c) hxxps://cuatro.example", nil)
	f.wait()
	c, err := f.m.GetCase("2", "2")
	if err != nil || c.Reason != campaignReason || len(f.s.removed) != 3 || len(f.s.timeouts) != 1 {
		t.Fatalf("caso=%+v err=%v borrados=%v", c, err, f.s.removed)
	}
	if !slices.Equal(c.Links, []string{"cuatro.example", "tres.example"}) {
		t.Fatalf("enlaces del caso: %v", c.Links)
	}
}

func TestDotEditedInOneChannelOnlyAsksForReview(t *testing.T) {
	f := newSpreadFixture(t)
	f.post("1", "11", ".", nil)
	f.edit("1", "11", ".", f.pictures(10, 4))
	f.unpunished()
	list := f.pending()
	if len(list) != 1 || list[0].Reason != baitReason || !list[0].ReviewOnly {
		t.Fatalf("se esperaba una sola revisión manual: %+v", list)
	}
	if len(f.s.notices) != 1 {
		t.Fatalf("avisos=%d", len(f.s.notices))
	}
	// The same channel twice is still one channel.
	f.post("2", "11", ".", nil)
	f.edit("2", "11", ".", f.pictures(20, 4))
	f.unpunished()
}

func TestBaitEditWithKnownScamImageStillKicks(t *testing.T) {
	f := newSpreadFixture(t)
	f.post("1", "11", ".", nil)
	f.edit("1", "11", ".", f.pictures(2, 4))
	f.wait()
	c, err := f.m.GetCase("2", "1")
	if err != nil || c.Reason != ScamImageReason || c.Kick != Applied || f.s.kicks != 1 {
		t.Fatalf("la referencia conocida debe expulsar: %+v (err=%v, expulsiones=%d)", c, err, f.s.kicks)
	}
}

func TestBaitEditIsReviewedEvenIfImagesCannotBeRead(t *testing.T) {
	f := newSpreadFixture(t)
	f.post("1", "11", ".", nil)
	broken := f.pictures(10, 4)
	for _, a := range broken {
		a.URL = f.url + "/rota"
	}
	f.edit("1", "11", ".", broken)
	f.unpunished()
	if list := f.pending(); len(list) != 1 || list[0].Reason != baitReason {
		t.Fatalf("revisión: %+v", list)
	}
}

func TestOrdinaryEditsAreNotPunished(t *testing.T) {
	for name, run := range map[string]func(*spreadFixture){
		"corrige una errata": func(f *spreadFixture) {
			for i, channel := range []string{"11", "12"} {
				id := fmt.Sprint(i + 1)
				f.post(id, channel, "Tengo un problema con el canal "+channel, nil)
				f.edit(id, channel, "Tengo un problema con el canal "+channel+", ya lo arreglé", nil)
			}
		},
		"mensaje corto que se completa": func(f *spreadFixture) {
			for i, channel := range []string{"11", "12", "13"} {
				id := fmt.Sprint(i + 1)
				f.post(id, channel, "ok", nil)
				f.edit(id, channel, "ok, lo miro luego en el canal "+channel, nil)
			}
		},
		"mensaje corto al que añade una sola imagen": func(f *spreadFixture) {
			for i, channel := range []string{"11", "12"} {
				id := fmt.Sprint(i + 1)
				f.post(id, channel, "mira", nil)
				f.edit(id, channel, "mira", f.pictures(10+i, 1))
			}
		},
		"pregunta larga a la que añade capturas": func(f *spreadFixture) {
			for i, channel := range []string{"11", "12"} {
				id := fmt.Sprint(i + 1)
				f.post(id, channel, "Me sale este error al compilar", nil)
				f.edit(id, channel, "Me sale este error al compilar", f.pictures(10*(i+1), 4))
			}
		},
		"mensaje que ya tenía las imágenes": func(f *spreadFixture) {
			for i, channel := range []string{"11", "12"} {
				id := fmt.Sprint(i + 1)
				f.post(id, channel, "", f.pictures(10*(i+1), 4))
				f.edit(id, channel, "capturas", f.pictures(10*(i+1), 4))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSpreadFixture(t)
			run(f)
			f.unpunished()
			if list := f.pending(); len(list) != 0 || len(f.s.notices) != 0 {
				t.Fatalf("no debía llegar a revisión: %+v (avisos=%d)", list, len(f.s.notices))
			}
		})
	}
}

func TestSameTextInThreeChannelsIsStoppedOnce(t *testing.T) {
	const text = "Regalo mi portátil, escríbeme por privado para recogerlo"
	f := newSpreadFixture(t)
	f.post("1", "11", text, nil)
	f.post("2", "12", text, nil)
	f.post("3", "12", text, nil) // the same channel does not count twice
	f.unpunished()
	f.post("4", "13", "otra cosa distinta", nil)
	f.edit("4", "13", "  **Regalo mi PORTÁTIL**, escríbeme por privado para recogerlo! ", nil)
	f.post("5", "14", text, nil) // a late copy joins the same case
	f.wait()
	slices.Sort(f.s.removed)
	if !slices.Equal(f.s.removed, []string{"1", "2", "3", "4", "5"}) || len(f.s.timeouts) != 1 || f.s.kicks != 0 {
		t.Fatalf("borrados=%v aislamientos=%d expulsiones=%d", f.s.removed, len(f.s.timeouts), f.s.kicks)
	}
	if left := time.Until(f.s.timeouts[0]); left < 23*time.Hour || left > 25*time.Hour {
		t.Fatalf("un texto sin imágenes ni enlaces aísla un día: %v", left)
	}
	c, err := f.m.GetCase("2", "4")
	if err != nil || c.Reason != repeatedTextReason || c.Status != "closed" || !strings.Contains(c.Result, "4 de 4 mensajes eliminados en 3 canales") {
		t.Fatalf("caso: %+v (err=%v)", c, err)
	}
	if len(f.s.notices) != 1 || !slices.Equal(buttonIDs(f.s.notices[0]), []string{"case:view:4"}) {
		t.Fatalf("avisos=%d; sin imágenes ni enlaces no hay nada que guardar", len(f.s.notices))
	}
}

func TestSamePicturesInThreeChannelsAreStopped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		images int
		slow   bool
	}{{"cuatro imágenes", 4, true}, {"cuatro imágenes a la vez", 4, false}, {"una imagen", 1, true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSpreadFixture(t)
			for i, channel := range []string{"11", "12", "13"} {
				f.post(fmt.Sprint(i+1), channel, "", f.pictures(10, tc.images))
				if tc.slow {
					f.wait()
				}
			}
			f.wait()
			slices.Sort(f.s.removed)
			if !slices.Equal(f.s.removed, []string{"1", "2", "3"}) || len(f.s.timeouts) != 1 {
				t.Fatalf("borrados=%v aislamientos=%d", f.s.removed, len(f.s.timeouts))
			}
			notice := f.notice(repeatedImageReason)
			if len(noticeImages(notice)) != tc.images || len(noticeButtons(notice)) != 3 {
				t.Fatalf("aviso: %q %v", noticeText(notice), buttonIDs(notice))
			}
		})
	}
}

// Size, dimensions and type are enough when the pictures cannot be opened.
func TestSameUnreadableFilesInThreeChannelsAreStopped(t *testing.T) {
	f := newSpreadFixture(t)
	for i, channel := range []string{"11", "12", "13"} {
		broken := f.pictures(10, 4)
		for n, a := range broken {
			a.URL, a.Size, a.Width, a.Height = f.url+"/rota", 1000+n, 800, 600
		}
		slices.Reverse(broken[:i+1]) // the order does not matter
		f.post(fmt.Sprint(i+1), channel, "", broken)
	}
	f.wait()
	if len(f.s.removed) != 3 || len(f.s.timeouts) != 1 {
		t.Fatalf("borrados=%v aislamientos=%d", f.s.removed, len(f.s.timeouts))
	}
	c, err := f.m.GetCase("2", "3")
	if err != nil || c.Reason != repeatedImageReason {
		t.Fatalf("caso: %+v (err=%v)", c, err)
	}
	notice := f.notice(repeatedImageReason)
	if text := noticeText(notice); !strings.Contains(text, "Imágenes que no se pudieron abrir: 4") {
		t.Errorf("aviso: %q", text)
	}
	if got := buttonIDs(notice); !slices.Equal(got, []string{"case:view:3"}) {
		t.Errorf("sin imágenes no hay nada que guardar: %v", got)
	}
}

func TestCampaignWithKnownScamDoesNotOfferToSaveIt(t *testing.T) {
	f := newSpreadFixture(t)
	for i, channel := range []string{"11", "12", "13"} {
		f.post(fmt.Sprint(i+1), channel, ".", nil)
	}
	f.edit("1", "11", ".", f.pictures(10, 4))
	f.edit("2", "12", ".", f.pictures(2, 4)) // width 2 is in the catalog
	f.wait()
	notice := f.notice(campaignReason)
	if text := noticeText(notice); !strings.Contains(text, "Ya estaba en la lista de estafas") || len(f.s.timeouts) != 1 {
		t.Fatalf("aviso: %q", text)
	}
	if got := buttonIDs(notice); !slices.Equal(got, []string{"case:view:2"}) {
		t.Fatalf("botones: %v", got)
	}
}

func TestSameLinksInThreeChannelsAreStopped(t *testing.T) {
	f := newSpreadFixture(t)
	for i, text := range []string{
		"https://uno.example/x https://www.dos.example https://discord.gg/abcd",
		"Mirad: <https://dos.example/> [aquí](https://uno.example/x?utm_source=a) discord.com/invite/abcd",
		"premio hxxps://uno.example/x www.dos.example, discord.gg/abcd!",
	} {
		f.post(fmt.Sprint(i+1), fmt.Sprint(11+i), text, nil)
	}
	f.wait()
	c, err := f.m.GetCase("2", "3")
	if err != nil || c.Reason != repeatedLinkReason || len(f.s.removed) != 3 || len(f.s.timeouts) != 1 {
		t.Fatalf("caso=%+v err=%v borrados=%v", c, err, f.s.removed)
	}
	if want := []string{"discord.gg/abcd", "dos.example", "uno.example"}; !slices.Equal(c.Links, want) {
		t.Fatalf("enlaces: %v", c.Links)
	}
	if left := time.Until(f.s.timeouts[0]); left < 6*24*time.Hour {
		t.Fatalf("aislamiento: %v", left)
	}
	notice := f.notice(repeatedLinkReason)
	if text := noticeText(notice); !strings.Contains(text, "`uno.example`") || len(noticeButtons(notice)) != 3 {
		t.Fatalf("aviso: %q", text)
	}
}

func TestWeakRepetitionOnlyAsksForReviewOnce(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		text         func(i int) string
		images       func(f *spreadFixture, i int) []*discordgo.MessageAttachment
	}{
		{"una imagen común entre otras distintas", similarImageReason, nil, func(f *spreadFixture, i int) []*discordgo.MessageAttachment {
			return append(f.pictures(10, 1), f.pictures(20+i, 1)...)
		}},
		{"el mismo enlace en respuestas distintas", repeatedLinkReason, func(i int) string {
			return fmt.Sprintf("para el error %d mira https://go.dev/doc", i)
		}, nil},
		{"un saludo largo", repeatedTextReason, func(int) string { return "buenos días a todos" }, nil},
		{"puntos sin editar", repeatedTextReason, func(i int) string { return strings.Repeat(".", i+1) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSpreadFixture(t)
			for i := range 4 {
				var text string
				var images []*discordgo.MessageAttachment
				if tc.text != nil {
					text = tc.text(i)
				}
				if tc.images != nil {
					images = tc.images(f, i)
				}
				f.post(fmt.Sprint(i+1), fmt.Sprint(11+i), text, images)
				f.wait()
			}
			f.unpunished()
			if list := f.pending(); len(list) != 1 || list[0].ID != "3" || list[0].Reason != tc.reason || len(f.s.notices) != 1 {
				t.Fatalf("se esperaba una revisión en el tercer canal: %+v (avisos=%d)", list, len(f.s.notices))
			}
		})
	}
}

func TestModeratorsMayRepeatAnAnnouncement(t *testing.T) {
	t.Setenv("MOD_ID", "77")
	f := newSpreadFixture(t)
	for i := range 3 {
		msg := spreadMessage(fmt.Sprint(i+1), fmt.Sprint(11+i), "Mañana a las ocho hay evento, apuntaos en https://eventos.example", nil)
		msg.Member = &discordgo.Member{Roles: []string{"77"}}
		f.m.messageHistory = make(map[string][]messageEntry) // the flood rule is another matter
		f.m.AnalyzeMessage(f.s, &discordgo.MessageCreate{Message: msg})
	}
	f.unpunished()
	if list := f.pending(); len(list) != 1 || list[0].Reason != repeatedTextReason {
		t.Fatalf("revisión: %+v", list)
	}
}

func TestForwardedScam(t *testing.T) {
	forward := func(f *spreadFixture, id, channel string, width int) {
		msg := spreadMessage(id, channel, "", nil)
		msg.MessageSnapshots = []discordgo.MessageSnapshot{{Message: &discordgo.Message{Attachments: f.pictures(width, 2)}}}
		f.m.AnalyzeMessage(f.s, &discordgo.MessageCreate{Message: msg})
		if len(msg.Attachments) != 0 {
			f.t.Fatal("el mensaje original no debe cambiar")
		}
		f.wait()
	}
	t.Run("una vez puede ser un aviso al equipo", func(t *testing.T) {
		f := newSpreadFixture(t)
		forward(f, "1", "11", 2)
		f.unpunished()
		if list := f.pending(); len(list) != 1 || !strings.HasPrefix(list[0].Reason, ScamImageReason) {
			t.Fatalf("revisión: %+v", list)
		}
	})
	t.Run("en tres canales es una campaña", func(t *testing.T) {
		f := newSpreadFixture(t)
		for i := range 3 {
			forward(f, fmt.Sprint(i+1), fmt.Sprint(11+i), 10)
		}
		if len(f.s.removed) != 3 || len(f.s.timeouts) != 1 {
			t.Fatalf("borrados=%v aislamientos=%d", f.s.removed, len(f.s.timeouts))
		}
	})
}

func TestCommonShortRepliesAreNotRepetition(t *testing.T) {
	for _, text := range []string{"hola", "gracias", "ok", "😂😂😂", "buenas!", "<:fiesta:123456789012345678>", "<@123456789012345678>", "https://tenor.com/view/risa-123", "https://discord.com/channels/2/3/4"} {
		f := newSpreadFixture(t)
		for i, channel := range []string{"11", "12", "13", "14"} {
			f.post(fmt.Sprint(i+1), channel, text, nil)
		}
		f.unpunished()
		if list := f.pending(); len(list) != 0 {
			t.Errorf("%q llegó a revisión: %+v", text, list)
		}
	}
}

func TestBotsAndAdministratorsAreNotTracked(t *testing.T) {
	t.Setenv("ADMIN_ID", "99")
	f := newSpreadFixture(t)
	for i, channel := range []string{"11", "12", "13"} {
		id := fmt.Sprint(i + 1)
		first := spreadMessage(id, channel, ".", nil)
		first.Member = &discordgo.Member{Roles: []string{"99"}}
		f.m.AnalyzeMessage(f.s, &discordgo.MessageCreate{Message: first})
		second := spreadMessage(id, channel, ".", f.pictures(10, 4))
		second.Member = first.Member
		f.m.AnalyzeMessageEdit(f.s, &discordgo.MessageUpdate{Message: second})
	}
	f.unpunished()
	if len(f.pending()) != 0 {
		t.Fatal("un administrador llegó a revisión")
	}
}

func TestCampaignWithoutCaseStoreDoesNotSanction(t *testing.T) {
	f := newSpreadFixture(t)
	blocked := filepath.Join(t.TempDir(), "archivo")
	if err := os.WriteFile(blocked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	f.m.cases = NewCaseStore(blocked)
	for i, channel := range []string{"11", "12", "13"} {
		id := fmt.Sprint(i + 1)
		f.post(id, channel, ".", nil)
		f.edit(id, channel, ".", f.pictures(10*(i+1), 4))
	}
	f.unpunished()
}

func TestCampaignReportsPartialResults(t *testing.T) {
	f := newSpreadFixture(t)
	f.s.timeoutErr = errors.New("jerarquía")
	f.s.deleteErr = map[string]error{
		"1": &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusNotFound}, Message: &discordgo.APIErrorMessage{Code: discordgo.ErrCodeUnknownMessage}},
		"3": errors.New("sin permiso"),
	}
	for i, channel := range []string{"11", "12", "13"} {
		f.post(fmt.Sprint(i+1), channel, ".", nil)
	}
	f.edit("1", "11", ".", f.pictures(10, 4))
	f.edit("2", "12", ".", f.pictures(20, 4))
	f.wait()
	c, err := f.m.GetCase("2", "2")
	if err != nil {
		t.Fatal(err)
	}
	// Message 1 was already gone: that is a success. Message 3 is still visible.
	if !strings.Contains(c.Result, "2 de 3 mensajes eliminados") || !strings.Contains(c.Result, "Aislamiento no aplicado") || !strings.Contains(c.Result, "Revisa <#13>") {
		t.Fatalf("resultado: %q", c.Result)
	}
	if list := f.pending(); len(list) != 1 || list[0].ID != "3" {
		t.Fatalf("el mensaje visible debe seguir pendiente: %+v", list)
	}
}

func TestSpreadWindowAndIsolation(t *testing.T) {
	start := time.Now()
	dot := func(tr *spreadTracker, guild, user, id, channel string, at time.Time) {
		msg := spreadMessage(id, channel, ".", nil)
		msg.GuildID, msg.Author = guild, &discordgo.User{ID: user}
		tr.note(msg, false, true, at)
	}
	bait := func(tr *spreadTracker, guild, user, id, channel string, at time.Time) sighting {
		msg := spreadMessage(id, channel, ".", []*discordgo.MessageAttachment{{ContentType: "image/png"}, {ContentType: "image/png"}})
		msg.GuildID, msg.Author = guild, &discordgo.User{ID: user}
		return tr.note(msg, true, true, at)
	}

	t.Run("las ediciones se cuentan aunque el punto sea antiguo", func(t *testing.T) {
		var tr spreadTracker
		dot(&tr, "2", "4", "1", "11", start)
		dot(&tr, "2", "4", "2", "12", start.Add(time.Minute))
		dot(&tr, "2", "4", "3", "13", start.Add(2*time.Minute))
		later := start.Add(6 * time.Hour)
		if got := bait(&tr, "2", "4", "1", "11", later); !got.bait || len(got.campaign) != 0 {
			t.Fatalf("primera edición: %+v", got)
		}
		if got := bait(&tr, "2", "4", "2", "12", later.Add(14*time.Minute)); len(got.campaign) != 3 || got.campaign[0].id != "2" {
			t.Fatalf("segunda edición: %+v", got)
		}
	})
	t.Run("ediciones separadas más de 15 minutos", func(t *testing.T) {
		var tr spreadTracker
		dot(&tr, "2", "4", "1", "11", start)
		dot(&tr, "2", "4", "2", "12", start)
		dot(&tr, "2", "4", "3", "13", start)
		bait(&tr, "2", "4", "1", "11", start.Add(time.Minute))
		if got := bait(&tr, "2", "4", "2", "12", start.Add(17*time.Minute)); !got.bait || len(got.campaign) != 0 {
			t.Fatalf("fuera de la ventana: %+v", got)
		}
	})
	t.Run("otro miembro y otro servidor no suman", func(t *testing.T) {
		var tr spreadTracker
		dot(&tr, "2", "4", "1", "11", start)
		dot(&tr, "2", "5", "2", "12", start)
		dot(&tr, "3", "4", "3", "13", start)
		bait(&tr, "2", "4", "1", "11", start)
		if got := bait(&tr, "2", "5", "2", "12", start); len(got.campaign) != 0 {
			t.Fatalf("otro miembro: %+v", got)
		}
		if got := bait(&tr, "3", "4", "3", "13", start); len(got.campaign) != 0 {
			t.Fatalf("otro servidor: %+v", got)
		}
	})
	t.Run("una edición sin verificar no autoriza la sanción", func(t *testing.T) {
		var tr spreadTracker
		dot(&tr, "2", "4", "1", "11", start)
		dot(&tr, "2", "4", "2", "12", start)
		dot(&tr, "2", "4", "3", "13", start)
		bait(&tr, "2", "4", "1", "11", start)
		msg := spreadMessage("2", "12", ".", []*discordgo.MessageAttachment{{ContentType: "image/png"}, {ContentType: "image/png"}})
		if got := tr.note(msg, true, false, start); !got.bait || len(got.campaign) != 0 {
			t.Fatalf("edición sin verificar: %+v", got)
		}
	})
	t.Run("si no se pudo abrir el caso, la siguiente edición lo reintenta", func(t *testing.T) {
		var tr spreadTracker
		for i := range 3 {
			dot(&tr, "2", "4", fmt.Sprint(i+1), fmt.Sprint(11+i), start)
		}
		bait(&tr, "2", "4", "1", "11", start)
		if got := bait(&tr, "2", "4", "2", "12", start); len(got.campaign) != 3 {
			t.Fatalf("primer intento: %+v", got)
		}
		tr.release(spreadMessage("2", "12", "", nil))
		if got := bait(&tr, "2", "4", "3", "13", start); len(got.campaign) != 3 || got.campaign[0].id != "3" {
			t.Fatalf("segundo intento: %+v", got)
		}
	})
	t.Run("repetición fuera de la ventana", func(t *testing.T) {
		var tr spreadTracker
		for i, at := range []time.Duration{0, 8 * time.Minute, 16 * time.Minute} {
			msg := spreadMessage(fmt.Sprint(i+1), fmt.Sprint(11+i), "Busco compañeros para un proyecto", nil)
			if got := tr.note(msg, false, true, start.Add(at)); got.decided() || got.review != "" {
				t.Fatalf("mensaje %d: %+v", i+1, got)
			}
		}
	})
	t.Run("una copia tardía se suma al caso abierto", func(t *testing.T) {
		var tr spreadTracker
		const text = "Regalo mi portátil, escríbeme por privado para recogerlo"
		for i := range 2 {
			tr.note(spreadMessage(fmt.Sprint(i+1), fmt.Sprint(11+i), text, nil), false, true, start)
		}
		third, fourth := spreadMessage("3", "13", text, nil), spreadMessage("4", "14", text, nil)
		if got := tr.note(third, false, true, start); len(got.campaign) != 3 {
			t.Fatalf("campaña: %+v", got)
		}
		if got := tr.note(fourth, false, true, start); got.joined != "3" || len(got.campaign) != 0 {
			t.Fatalf("copia tardía: %+v", got)
		}
		tr.setStatus(fourth, Applied)
		if late := tr.late(third); len(late) != 1 || late[0].id != "4" {
			t.Fatalf("recuento: %+v", late)
		}
		tr.forget("2", "4")
		if got := tr.note(spreadMessage("5", "15", text, nil), false, true, start); got.decided() {
			t.Fatalf("tras «no es estafa» se empieza de cero: %+v", got)
		}
	})
	t.Run("la memoria queda limitada", func(t *testing.T) {
		var tr spreadTracker
		for i := range 3 * spreadPerAuthor {
			dot(&tr, "2", "4", fmt.Sprint(i+1), "11", start)
		}
		if n := len(tr.authors["2:4"]); n != spreadPerAuthor {
			t.Fatalf("entradas del autor: %d", n)
		}
		tr.sweep(start.Add(25 * time.Hour))
		if len(tr.authors) != 0 {
			t.Fatalf("quedaron %d autores tras caducar", len(tr.authors))
		}
	})
}

// texture is a deterministic, smooth picture with enough detail for the hash.
func texture(seed float64) image.Image {
	small := image.NewRGBA(image.Rect(0, 0, 24, 16))
	for y := range 16 {
		for x := range 24 {
			v := math.Sin(float64(x)*12.9898+float64(y)*78.233+seed) * 43758.5453
			c := uint8(255 * (v - math.Floor(v)))
			small.Set(x, y, color.RGBA{c, c, c, 255})
		}
	}
	return resizeImage(small, 480, 320)
}

func TestDetailHashSurvivesCopiesButSeparatesPictures(t *testing.T) {
	original := texture(1)
	recompressed := func(img image.Image) image.Image {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 35}); err != nil {
			t.Fatal(err)
		}
		out, err := jpeg.Decode(&buf)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	crop := image.NewRGBA(image.Rect(0, 0, 384, 256))
	draw.Draw(crop, crop.Bounds(), original, image.Pt(48, 32), draw.Src)
	frame := image.NewRGBA(image.Rect(0, 0, 520, 360))
	draw.Draw(frame, frame.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(frame, image.Rect(20, 20, 500, 340), original, image.Point{}, draw.Src)

	markOf := func(img image.Image) imageMark { return markImage(img, fingerprint(img)) }
	mark := markOf(original)
	for name, copied := range map[string]image.Image{
		"idéntica": texture(1), "recomprimida": recompressed(original), "a la mitad": resizeImage(original, 240, 160),
		"recortada": crop, "con marco": frame, "recorte recomprimido": recompressed(crop),
	} {
		if !mark.same(markOf(copied)) {
			t.Errorf("%s: no reconoce la copia", name)
		}
	}
	// Only whole copies are equal enough for a sanction.
	for name, copied := range map[string]image.Image{"recomprimida": recompressed(original), "a la mitad": resizeImage(original, 240, 160)} {
		if !mark.equal(markOf(copied)) {
			t.Errorf("%s: debe contar como la misma imagen", name)
		}
	}
	for name, copied := range map[string]image.Image{"recortada": crop, "con marco": frame} {
		if mark.equal(markOf(copied)) || samePictures([]imageMark{mark}, []imageMark{markOf(copied)}) {
			t.Errorf("%s: no basta para sancionar", name)
		}
	}
	other := markOf(texture(2))
	if samePictures([]imageMark{mark, other}, []imageMark{mark, markOf(texture(3))}) || !samePictures([]imageMark{mark, other}, []imageMark{other, mark, markOf(texture(3))}) {
		t.Error("con varias imágenes deben repetirse al menos dos")
	}
	for seed := 2.0; seed < 12; seed++ {
		if mark.same(markOf(texture(seed))) {
			t.Errorf("confunde la imagen %v con la original", seed)
		}
	}
	// Plain pictures have no detail to compare: only identical pixels count.
	black, white := image.NewGray(image.Rect(0, 0, 400, 300)), image.NewRGBA(image.Rect(0, 0, 400, 300))
	draw.Draw(white, white.Bounds(), image.White, image.Point{}, draw.Src)
	if markOf(black).same(markOf(white)) {
		t.Error("dos imágenes lisas distintas no son la misma")
	}
	if !markOf(black).same(markOf(black)) {
		t.Error("la misma imagen lisa debe coincidir consigo misma")
	}
}
