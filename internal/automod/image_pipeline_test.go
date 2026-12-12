package automod

import (
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
)

func TestAnalyzeMessageAtImageCapacityNotifiesWithoutSanction(t *testing.T) {
	m := &Manager{
		GuildConfig:    map[string]*Config{"guild": {LogChannelID: "staff"}},
		messageHistory: make(map[string][]messageEntry), LastActivity: make(map[string]time.Time),
	}
	for range 2 {
		if !m.imageJobs.admit() {
			t.Fatal("could not occupy an image slot")
		}
		defer m.imageJobs.done()
	}
	// No previous activity: a single image qualifies for scanning.
	msg := &discordgo.Message{ID: "message", GuildID: "guild", ChannelID: "chat", Author: &discordgo.User{ID: "user"},
		Attachments: []*discordgo.MessageAttachment{{Filename: "photo.png", ContentType: "image/png"}},
	}
	s := &actionSession{}
	m.AnalyzeMessage(s, &discordgo.MessageCreate{Message: msg})
	if s.sends != 1 || s.noticeChannel != "staff" || s.notice == nil || !strings.Contains(s.notice.Content, "Imagen no analizada: capacidad agotada") {
		t.Errorf("expected one capacity notice in staff, got sends=%d channel=%q notice=%+v", s.sends, s.noticeChannel, s.notice)
	}
	if s.deletes != 0 || s.timeouts != 0 || s.kicks != 0 {
		t.Errorf("unexpected sanctions: deletes=%d timeouts=%d kicks=%d", s.deletes, s.timeouts, s.kicks)
	}
}

func TestImageJobsBoundAndDrain(t *testing.T) {
	var j imageJobs
	if !j.admit() || !j.admit() || j.admit() {
		t.Fatal("bad concurrency bound")
	}
	done := make(chan struct{})
	go func() { j.stop(); close(done) }()
	select {
	case <-done:
		t.Fatal("stop did not wait")
	case <-time.After(20 * time.Millisecond):
	}
	j.done()
	j.done()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stop did not drain")
	}
	if j.admit() {
		t.Fatal("admitted after stop")
	}
}
