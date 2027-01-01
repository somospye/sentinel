package automod

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// imageJobs coordinates both inference and reference creation with shutdown.
type imageJobs struct {
	mu      sync.Mutex
	closed  bool
	active  sync.WaitGroup
	slots   chan struct{}
	waiting int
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
	if m.semantic != nil {
		m.semantic.close()
	}
	if m.graphic != nil {
		m.graphic.Close()
	}
	if m.Scanner != nil {
		m.Scanner.Close()
	}
	if m.NSFW != nil {
		m.NSFW.Close()
	}
}

func (m *Manager) AddScamReference(guild, url string) (string, error) {
	if !validID(guild) {
		return "", fmt.Errorf("servidor inválido")
	}
	if !m.imageJobs.admit() {
		return "", fmt.Errorf("capacidad agotada o cierre")
	}
	defer m.imageJobs.done()
	return m.addReference(guild, url)
}

// addReference must run in an image slot.
func (m *Manager) addReference(guild, url string) (string, error) {
	scanner, ok := m.Scanner.(*CLIPScanner)
	if !ok || scanner == nil {
		return "", fmt.Errorf("modelo no disponible")
	}
	img, err := DownloadImage(url)
	if err != nil {
		return "", err
	}
	ref, err := scanner.reference("", img)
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
	ref.Name = filepath.Base(name)
	scanner.mu.Lock()
	scanner.guildImages[guild] = append(scanner.guildImages[guild], ref)
	scanner.mu.Unlock()
	m.cache.invalidate()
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
		if !guild.IsDir() || !validID(guild.Name()) {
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
			ref, err := scanner.reference(entry.Name(), img)
			if err != nil {
				fmt.Printf("Error procesando referencia: %v\n", err)
				scanner.mu.Lock()
				scanner.guildErrors[guild.Name()] = err
				scanner.mu.Unlock()
				continue
			}
			scanner.mu.Lock()
			scanner.guildImages[guild.Name()] = append(scanner.guildImages[guild.Name()], ref)
			scanner.mu.Unlock()
		}
	}
}
