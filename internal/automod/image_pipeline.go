package automod

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
)

// imageJobs coordinates both inference and reference creation with shutdown.
type imageJobs struct {
	mu     sync.Mutex
	closed bool
	active sync.WaitGroup
	slots  chan struct{}
}

func (j *imageJobs) admit() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return false
	}
	if j.slots == nil {
		j.slots = make(chan struct{}, 2)
	}
	select {
	case j.slots <- struct{}{}:
		j.active.Add(1)
		return true
	default:
		return false
	}
}
func (j *imageJobs) done() { <-j.slots; j.active.Done() }
func (j *imageJobs) stop() { j.mu.Lock(); j.closed = true; j.mu.Unlock(); j.active.Wait() }

func (m *Manager) CloseImages() {
	m.imageJobs.stop()
	if m.Scanner != nil {
		m.Scanner.Close()
	}
	if m.NSFW != nil {
		m.NSFW.Close()
	}
}

func (m *Manager) imageUnanalysed(s BotSession, msg *discordgo.Message, why string) {
	detail := fmt.Sprintf("Imagen no analizada: %s (mensaje %s, canal %s)", why, msg.ID, msg.ChannelID)
	fmt.Println(detail)
	if channel := m.GetLogChannel(msg.GuildID); channel != "" {
		if _, err := s.ChannelMessageSendComplex(channel, &discordgo.MessageSend{Content: detail}); err != nil {
			fmt.Printf("Error registrando imagen no analizada: %v\n", err)
		}
	}
}

func (m *Manager) analyzeImages(s BotSession, msg *discordgo.Message, attachments []*discordgo.MessageAttachment, context string) {
	var images []*discordgo.MessageAttachment
	for _, a := range attachments {
		if a != nil && isImageAttachment(a) {
			images = append(images, a)
		}
	}
	if len(images) == 0 {
		return
	}
	if len(attachments) > 10 {
		m.imageUnanalysed(s, msg, "más de 10 adjuntos")
		return
	}
	if !m.imageJobs.admit() {
		m.imageUnanalysed(s, msg, "capacidad agotada o cierre")
		return
	}
	go func() {
		defer m.imageJobs.done()
		var nsfwHit bool
		failed := false
		for _, attachment := range images {
			img, err := DownloadImage(attachment.URL)
			if err != nil {
				m.imageUnanalysed(s, msg, "no se pudo leer o procesar el adjunto")
				failed = true
				continue
			}
			if m.Scanner == nil {
				m.imageUnanalysed(s, msg, "modelo scam no disponible")
				failed = true
			} else {
				hit, err := m.Scanner.CompareGuild(msg.GuildID, img)
				if err != nil {
					m.imageUnanalysed(s, msg, "no se pudo leer o procesar el adjunto")
					failed = true
				} else if hit {
					m.HandleScam(s, msg, ScamImageReason, "", nil)
					return
				}
			}
			if m.IsNSFWEnabled(msg.GuildID) {
				if m.NSFW == nil {
					m.imageUnanalysed(s, msg, "modelo NSFW no disponible")
					failed = true
					continue
				}
				hit, _, err := m.NSFW.Classify(img)
				if err != nil {
					m.imageUnanalysed(s, msg, "no se pudo leer o procesar el adjunto")
					failed = true
				} else if hit {
					nsfwHit = true
				}
			}
		}
		// A failed scam scan cannot safely be treated as an NSFW-only result.
		if !failed && nsfwHit {
			m.TakeAction(s, msg, "Contenido NSFW", "", 7*24*time.Hour, nil)
		}
	}()
}

func validGuildID(id string) bool {
	if id == "" {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func (m *Manager) AddScamReference(guild, url string) (string, error) {
	if !validGuildID(guild) {
		return "", fmt.Errorf("servidor inválido")
	}
	if !m.imageJobs.admit() {
		return "", fmt.Errorf("capacidad agotada o cierre")
	}
	defer m.imageJobs.done()
	scanner, ok := m.Scanner.(*CLIPScanner)
	if !ok || scanner == nil {
		return "", fmt.Errorf("modelo no disponible")
	}
	img, err := DownloadImage(url)
	if err != nil {
		return "", err
	}
	emb, err := scanner.session.Run(img)
	if err != nil {
		return "", err
	}
	scanner.mu.RLock()
	unavailable := scanner.referenceErr != nil || scanner.guildErrors[guild] != nil
	scanner.mu.RUnlock()
	if unavailable {
		return "", fmt.Errorf("catálogo no disponible")
	}
	dir := filepath.Join(filepath.Dir(m.configPath), "references", guild)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".reference-*.tmp")
	if err != nil {
		return "", err
	}
	name := f.Name()
	committed := false
	defer func() {
		f.Close()
		if !committed {
			os.Remove(name)
		}
	}()
	if err = png.Encode(f, img); err != nil {
		return "", err
	}
	if stat, statErr := f.Stat(); statErr != nil {
		return "", statErr
	} else if stat.Size() > maxImageBytes {
		return "", fmt.Errorf("referencia codificada demasiado grande")
	}
	if err = f.Sync(); err != nil {
		return "", err
	}
	if err = f.Close(); err != nil {
		return "", err
	}
	final := filepath.Join(dir, strings.TrimPrefix(filepath.Base(name), ".")+".png")
	if err = os.Rename(name, final); err != nil {
		return "", err
	}
	name = final
	scanner.mu.Lock()
	scanner.guildImages[guild] = append(scanner.guildImages[guild], ScamImage{Name: filepath.Base(name), Embedding: emb})
	scanner.mu.Unlock()
	committed = true
	return filepath.Base(name), nil
}

func (m *Manager) LoadGuildReferences() {
	scanner, ok := m.Scanner.(*CLIPScanner)
	if !ok || scanner == nil {
		return
	}
	root := filepath.Join(filepath.Dir(m.configPath), "references")
	guilds, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		fmt.Printf("Error leyendo referencias: %v\n", err)
		scanner.mu.Lock()
		scanner.referenceErr = err
		scanner.mu.Unlock()
		return
	}
	for _, guild := range guilds {
		if !guild.IsDir() || !validGuildID(guild.Name()) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(root, guild.Name()))
		if err != nil {
			fmt.Printf("Error leyendo referencias: %v\n", err)
			scanner.mu.Lock()
			scanner.guildErrors[guild.Name()] = err
			scanner.mu.Unlock()
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".png") {
				continue
			}
			img, err := loadImage(filepath.Join(root, guild.Name(), entry.Name()))
			if err != nil {
				fmt.Printf("Error cargando referencia: %v\n", err)
				scanner.mu.Lock()
				scanner.guildErrors[guild.Name()] = err
				scanner.mu.Unlock()
				continue
			}
			emb, err := scanner.session.Run(img)
			if err != nil {
				fmt.Printf("Error procesando referencia: %v\n", err)
				scanner.mu.Lock()
				scanner.guildErrors[guild.Name()] = err
				scanner.mu.Unlock()
				continue
			}
			scanner.mu.Lock()
			scanner.guildImages[guild.Name()] = append(scanner.guildImages[guild.Name()], ScamImage{Name: entry.Name(), Embedding: emb})
			scanner.mu.Unlock()
		}
	}
}
