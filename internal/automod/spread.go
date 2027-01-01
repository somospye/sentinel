package automod

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

// The same message in several channels is the main sign of a hijacked account.
// Every post and edit of a member is remembered for a short time and compared
// by text, links and files, so the pattern is visible even when nothing is in
// the scam catalog or a picture cannot be opened. The "MrBeast" scam also posts
// a harmless dot in many channels and edits each one later.
const (
	spreadWindow   = 15 * time.Minute
	spreadChannels = 3 // copies in this many channels are removed

	baitEdits  = 2              // channels where a dot became pictures or links
	baitLoad   = 2              // pictures and links that make a dot a bait
	baitRunes  = 5              // ".", "..", "hey", "hola"
	baitMemory = 24 * time.Hour // the edit may arrive hours after the dot

	// Letters of a text without links. "hola" or "gracias" in many channels is
	// normal, and "buenos días a todos" only deserves a look.
	repeatLetters = 20
	reviewLetters = 12

	spreadPerAuthor = 64
	spreadTotal     = 50_000

	campaignTimeout = 7 * 24 * time.Hour
	textTimeout     = 24 * time.Hour // nothing but text: it may be an honest question
)

// Copies sent in the same second arrive while the first ones are being removed.
var campaignSettle = 2 * time.Second

const (
	baitReason          = "Mensaje corto editado para añadir varias imágenes o enlaces"
	campaignReason      = "Mensaje corto editado en varios canales"
	repeatedTextReason  = "Mismo mensaje en varios canales"
	repeatedImageReason = "Mismas imágenes en varios canales"
	repeatedFileReason  = "Mismos archivos en varios canales"
	repeatedLinkReason  = "Mismos enlaces en varios canales"
	similarImageReason  = "Imágenes parecidas en varios canales"
)

// spreadPost keeps hashes and file sizes, never the text or the pictures.
type spreadPost struct {
	id, channel string
	created, at time.Time // at moves with every real change
	content     [32]byte
	links       [][32]byte
	files       string // size, dimensions and type of every attachment
	images      int
	marks       []imageMark

	opening  [32]byte
	short    bool // published as a few characters and nothing else
	edited   bool
	bait     bool   // short, and later edited to carry several pictures or links
	reported bool   // its repetition already produced a review
	handled  string // case that removes this message
	status   OperationStatus
}

type spreadTracker struct {
	mu        sync.Mutex
	authors   map[string][]*spreadPost
	nextSweep time.Time
}

// sighting is what a message means together with the member's other messages.
type sighting struct {
	bait     bool
	review   string       // repetition that a person should look at
	reason   string       // why the campaign is removed
	campaign []spreadPost // messages to remove, the triggering one first
	joined   string       // case that is already removing its copies
}

func (s sighting) decided() bool { return s.joined != "" || len(s.campaign) > 0 }

func spreadAuthor(msg *discordgo.Message) string { return msg.GuildID + ":" + msg.Author.ID }

// A moderator may publish an announcement in several channels.
func moderator(msg *discordgo.Message) bool {
	role := os.Getenv("MOD_ID")
	return role != "" && msg.Member != nil && slices.Contains(msg.Member.Roles, role)
}

// contentKey ignores punctuation, formatting and the way a link is written. It
// also counts the letters, because a short text says nothing when repeated.
func contentKey(content string, links []string) (key [32]byte, letters int) {
	words := plainWords(content)
	for _, r := range words {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			letters++
		}
	}
	if words == "" && len(links) == 0 {
		if words = normalizedText(content); words == "" || linkPattern.MatchString(content) {
			return key, 0
		}
		if strings.Trim(words, ".,-_·* ") == "" {
			words = "." // ".", ".." and "-" are the same opening
		}
	}
	return sha256.Sum256([]byte(words + "\n" + strings.Join(links, "\n"))), letters
}

// fileKey recognizes the same files without opening them. Discord keeps the
// bytes of a file, so a picture that the bot cannot read still counts.
func fileKey(attachments []*discordgo.MessageAttachment) string {
	var files []string
	for _, a := range attachments {
		if a == nil || a.Size <= 0 {
			return ""
		}
		files = append(files, fmt.Sprintf("%d:%dx%d:%s", a.Size, a.Width, a.Height, strings.ToLower(a.ContentType)))
	}
	slices.Sort(files)
	return strings.Join(files, "|")
}

// note records a post or an edit. act is false when the edit could not be
// verified: it may ask for review but never authorize a sanction.
func (t *spreadTracker) note(msg *discordgo.Message, edit, act bool, now time.Time) sighting {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !now.Before(t.nextSweep) {
		t.sweep(now)
	}
	author := spreadAuthor(msg)
	addresses := linkSet(msg.Content)
	content, letters := contentKey(msg.Content, addresses)
	links := make([][32]byte, len(addresses))
	for i, address := range addresses {
		links[i] = sha256.Sum256([]byte(address))
	}
	files, images := fileKey(msg.Attachments), countImageAttachments(msg.Attachments)
	p := t.find(author, msg.ID)
	switch {
	case p == nil:
		p = &spreadPost{id: msg.ID, channel: msg.ChannelID, created: now, at: now, opening: content}
		// An edit of an unknown message says nothing about how it started.
		p.short = !edit && len(msg.Attachments) == 0 && len(links) == 0 && utf8.RuneCountInString(strings.TrimSpace(msg.Content)) <= baitRunes
		t.add(author, p)
	case edit && (content != p.content || files != p.files || images != p.images):
		p.edited, p.at = true, now
		p.bait = p.bait || (p.short && images+len(links) >= baitLoad)
	}
	p.content, p.links, p.files, p.images = content, links, files, images

	s := sighting{bait: p.bait}
	if p.handled != "" {
		return s
	}
	recent := func(q *spreadPost) bool { return now.Sub(q.at) <= spreadWindow }
	sameText := func(q *spreadPost) bool { return recent(q) && q.content == content }
	trusted := act && !moderator(msg)
	fileReason := repeatedImageReason
	if images < len(msg.Attachments) {
		fileReason = repeatedFileReason
	}
	for _, rule := range []struct {
		applies bool
		act     bool
		reason  string
		same    func(*spreadPost) bool
	}{
		{act && p.bait, true, campaignReason, t.baits(author, now)},
		{files != "", trusted, fileReason, func(q *spreadPost) bool { return recent(q) && q.files == files }},
		{len(links) >= 2, trusted, repeatedLinkReason, func(q *spreadPost) bool { return recent(q) && slices.Equal(q.links, links) }},
		{len(links) > 0 || letters >= repeatLetters, trusted, repeatedTextReason, sameText},
		// One link with other words may be a helpful answer. A dot is nothing yet.
		{len(links) > 0, false, repeatedLinkReason, func(q *spreadPost) bool {
			return recent(q) && slices.ContainsFunc(q.links, func(link [32]byte) bool { return slices.Contains(links, link) })
		}},
		{letters >= reviewLetters || content == dotKey, false, repeatedTextReason, sameText},
	} {
		if !rule.applies || rule.same == nil {
			continue
		}
		found := settle(p, t.gather(author, p, rule.same), rule.reason, rule.act)
		if found.decided() {
			found.bait = p.bait
			return found
		}
		if s.review == "" {
			s.review = found.review
		}
	}
	return s
}

var dotKey, _ = contentKey(".", nil)

// baits matches the dots already edited into pictures or links and the
// identical ones still waiting. It is nil until two channels were edited.
func (t *spreadTracker) baits(author string, now time.Time) func(*spreadPost) bool {
	var edited []*spreadPost
	channels := map[string]bool{}
	for _, q := range t.authors[author] {
		if q.bait && now.Sub(q.at) <= spreadWindow {
			edited = append(edited, q)
			channels[q.channel] = true
		}
	}
	if len(channels) < baitEdits {
		return nil
	}
	return func(q *spreadPost) bool {
		return slices.Contains(edited, q) || (q.short && !q.edited && slices.ContainsFunc(edited, func(b *spreadPost) bool {
			return b.opening == q.opening && q.opening != [32]byte{} && b.created.Sub(q.created).Abs() <= spreadWindow
		}))
	}
}

// gather returns p and the member's messages that match.
func (t *spreadTracker) gather(author string, p *spreadPost, same func(*spreadPost) bool) []*spreadPost {
	group := []*spreadPost{p}
	for _, q := range t.authors[author] {
		if q != p && same(q) {
			group = append(group, q)
		}
	}
	return group
}

// settle decides about a group of copies. The caller holds the lock, so that
// simultaneous events cannot apply the sanction twice: the first one claims
// every copy and the later ones join its case.
func settle(p *spreadPost, group []*spreadPost, reason string, act bool) (s sighting) {
	channels, handled, reported := map[string]bool{}, "", false
	for _, q := range group {
		channels[q.channel] = true
		reported = reported || q.reported
		if q.handled != "" {
			handled = q.handled
		}
	}
	switch {
	case act && handled != "":
		p.handled, s.joined = handled, handled
	case len(channels) < spreadChannels:
	case act:
		s.reason = reason
		for _, q := range group {
			q.handled = p.id
			s.campaign = append(s.campaign, *q)
		}
	case !reported:
		s.review = reason
		for _, q := range group {
			q.reported = true
		}
	}
	return s
}

// release forgets a claim that could not be acted on.
func (t *spreadTracker) release(msg *discordgo.Message) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, p := range t.authors[spreadAuthor(msg)] {
		if p.handled == msg.ID {
			p.handled = ""
		}
	}
}

// handledBy returns the case that already removed this message, if any.
func (t *spreadTracker) handledBy(msg *discordgo.Message) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p := t.find(spreadAuthor(msg), msg.ID); p != nil {
		return p.handled
	}
	return ""
}

// forget starts again with a member whose campaign was not a scam.
func (t *spreadTracker) forget(guild, user string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.authors, guild+":"+user)
}

func (t *spreadTracker) setStatus(msg *discordgo.Message, status OperationStatus) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p := t.find(spreadAuthor(msg), msg.ID); p != nil {
		p.status = status
	}
}

// late returns the copies that removed themselves after the case was opened.
func (t *spreadTracker) late(msg *discordgo.Message) []spreadPost {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []spreadPost
	for _, p := range t.authors[spreadAuthor(msg)] {
		if p.handled == msg.ID && p.status != "" {
			out = append(out, *p)
		}
	}
	return out
}

// pictures compares what was seen inside the images, which finds the copies
// that were saved again and have another size.
func (t *spreadTracker) pictures(msg *discordgo.Message, marks []imageMark, act bool, now time.Time) sighting {
	t.mu.Lock()
	defer t.mu.Unlock()
	author := spreadAuthor(msg)
	p := t.find(author, msg.ID)
	if p == nil || len(marks) == 0 {
		return sighting{}
	}
	p.marks = marks
	if p.handled != "" {
		return sighting{}
	}
	recent := func(q *spreadPost) bool { return now.Sub(q.at) <= spreadWindow }
	s := settle(p, t.gather(author, p, func(q *spreadPost) bool { return recent(q) && samePictures(marks, q.marks) }), repeatedImageReason, act)
	if s.decided() || s.review != "" {
		return s
	}
	return settle(p, t.gather(author, p, func(q *spreadPost) bool {
		return recent(q) && slices.ContainsFunc(marks, func(mark imageMark) bool { return slices.ContainsFunc(q.marks, mark.same) })
	}), similarImageReason, false)
}

func (t *spreadTracker) find(author, id string) *spreadPost {
	for _, p := range t.authors[author] {
		if p.id == id {
			return p
		}
	}
	return nil
}

func (t *spreadTracker) add(author string, p *spreadPost) {
	if t.authors == nil {
		t.authors = map[string][]*spreadPost{}
	}
	posts := append(t.authors[author], p)
	if extra := len(posts) - spreadPerAuthor; extra > 0 {
		posts = slices.Delete(posts, 0, extra)
	}
	t.authors[author] = posts
}

// sweep drops expired posts. On a very busy server the dots waiting for an
// edit are remembered for less time instead of growing without limit.
func (t *spreadTracker) sweep(now time.Time) {
	t.nextSweep = now.Add(time.Minute)
	for memory := baitMemory; ; memory /= 2 {
		total := 0
		for author, posts := range t.authors {
			posts = slices.DeleteFunc(posts, func(p *spreadPost) bool {
				if p.short && !p.edited {
					return now.Sub(p.at) > memory
				}
				return now.Sub(p.at) > spreadWindow
			})
			if len(posts) == 0 {
				delete(t.authors, author)
				continue
			}
			t.authors[author] = posts
			total += len(posts)
		}
		if total <= spreadTotal || memory <= spreadWindow {
			return
		}
	}
}

// cargo is what a message carries, kept only while it is being moderated.
type cargo struct {
	pictures []picture
	links    []string
	files    int
}

func cargoOf(msg *discordgo.Message) cargo {
	return cargo{pictures: picturesOf(msg), links: linkSet(msg.Content), files: len(msg.Attachments)}
}

// stopCampaign isolates the member first and then removes every copy, so they
// disappear without waiting for the image models. It returns false when
// nothing was done because the case could not be opened.
func (m *Manager) stopCampaign(s BotSession, msg *discordgo.Message, seen sighting, load cargo, look func([]picture) evidence) bool {
	if err := m.startAction(s, msg, seen.reason); err != nil {
		return errors.Is(err, errDuplicateCase)
	}
	// Discord may drop the files as soon as the message is deleted.
	looked := make(chan evidence, 1)
	go func() { looked <- look(load.pictures) }()

	result := ActionResult{Links: m.unknownScamLinks(msg.GuildID, load.links)}
	duration := campaignTimeout
	if load.files == 0 && len(load.pictures) == 0 && len(load.links) == 0 {
		duration = textTimeout
	}
	until := time.Now().UTC().Add(duration)
	result.Timeout = operationStatus(s.GuildMemberTimeout(msg.GuildID, msg.Author.ID, &until))
	if result.Timeout == Applied {
		result.TimeoutUntil = &until
	}
	posts := seen.campaign
	for i := range posts {
		posts[i].status = operationStatus(s.ChannelMessageDelete(posts[i].channel, posts[i].id))
	}
	result.Deletion = posts[0].status
	time.Sleep(campaignSettle)
	posts = append(posts, m.spread.late(msg)...)

	channels := map[string]bool{}
	var removed, visible []string
	for _, p := range posts {
		if p.status == Applied {
			removed = append(removed, p.id)
		} else {
			visible = append(visible, "<#"+p.channel+">")
		}
		channels[p.channel] = true
	}
	result.Summary = fmt.Sprintf("%d de %d mensajes eliminados en %d canales%s", len(removed), len(posts), len(channels), result.MessageActions.timeoutSummary())
	result.Removed = len(removed)
	if len(visible) > 0 {
		result.Summary += " · Revisa " + strings.Join(visible, ", ")
	}
	// A message that is still visible keeps its open review.
	if err := m.cases.absorb(msg.GuildID, msg.ID, removed); err != nil {
		fmt.Printf("Error cerrando casos de la campaña: %v\n", err)
	}
	shown := <-looked
	shown.spoiler = true
	shown.unsaved = shown.unsaved || len(result.Links) > 0
	if len(result.Links) > 0 {
		shown.notes = append(shown.notes, "Enlaces: "+linkList(result.Links))
	}
	m.actionNotice(s, msg, seen.reason, &result, shown)
	return true
}

func linkList(links []string) string {
	var out []string
	for i, link := range links {
		if i == 5 {
			out = append(out, fmt.Sprintf("y %d más", len(links)-i))
			break
		}
		if r := []rune(link); len(r) > 80 {
			link = string(r[:79]) + "…"
		}
		out = append(out, "`"+link+"`")
	}
	return strings.Join(out, ", ")
}

// removeCopy deletes a message whose copies belong to an open or closed case.
func (m *Manager) removeCopy(s BotSession, msg *discordgo.Message, into string) {
	status := operationStatus(s.ChannelMessageDelete(msg.ChannelID, msg.ID))
	m.spread.setStatus(msg, status)
	if status != Applied {
		m.alert(s, msg, "no se pudo borrar otra copia de un mensaje ya sancionado")
		return
	}
	if err := m.cases.absorb(msg.GuildID, into, []string{msg.ID}); err != nil {
		fmt.Printf("Error cerrando la revisión de una copia: %v\n", err)
	}
}

// lookInSlot waits for an image slot, for callers that do not have one.
func (m *Manager) lookInSlot(guild string, cfg Config) func([]picture) evidence {
	return func(pictures []picture) evidence {
		if len(pictures) == 0 {
			return evidence{}
		}
		done := make(chan evidence, 1)
		if !m.imageJobs.submit(func() { done <- m.campaignPictures(guild, cfg, pictures) }) {
			return evidence{notes: []string{"Imágenes sin abrir: capacidad agotada o cierre"}}
		}
		return <-done
	}
}

// campaignPictures prepares what the notice shows. It must run in an image
// slot. What the detectors already know decides whether staff is asked.
func (m *Manager) campaignPictures(guild string, cfg Config, pictures []picture) evidence {
	var out evidence
	known, hidden, sexual := false, 0, 0
	for _, pic := range pictures {
		if len(out.images) == maxEvidence {
			break
		}
		img, _, err := pic.open()
		if err != nil {
			hidden++
			continue
		}
		r := m.scanImage(guild, img, cfg)
		known = known || r.scam
		if r.sexual {
			sexual++ // neither shown nor useful as a reference
			continue
		}
		out.images = append(out.images, evidenceImage(img))
	}
	if sexual > 0 {
		out.notes = append(out.notes, fmt.Sprintf("Imágenes sexuales que no se muestran: %d", sexual))
	}
	if hidden > 0 {
		out.notes = append(out.notes, fmt.Sprintf("Imágenes que no se pudieron abrir: %d", hidden))
	}
	if known {
		out.notes = append(out.notes, "Ya estaba en la lista de estafas")
	}
	out.unsaved = len(out.images) > 0 && !known
	return out
}
