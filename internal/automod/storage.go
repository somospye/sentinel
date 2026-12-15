package automod

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// Keep the previous file intact until the complete replacement is on disk.
func writeJSON(path string, value any) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".sentinel-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(value); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
