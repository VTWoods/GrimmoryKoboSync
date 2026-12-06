package sync

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// LocalBook records a book currently synced onto the Kobo filesystem.
type LocalBook struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Author    string    `json:"author"`
	Version   string    `json:"version"`
	LocalPath string    `json:"local_path"`
	Size      int64     `json:"size"`
	SyncedAt  time.Time `json:"synced_at"`
}

// State tracks incremental sync tokens and downloaded books between runs.
type State struct {
	SyncToken string               `json:"sync_token,omitempty"`
	LastSync  time.Time            `json:"last_sync"`
	Books     map[string]LocalBook `json:"books"`
}

// LoadState reads the JSON sync manifest, returning an empty State if the file does not exist.
func LoadState(path string) (State, error) {
	st := State{
		Books: make(map[string]LocalBook),
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return st, fmt.Errorf("read state %q: %w", path, err)
	}

	if err := json.Unmarshal(data, &st); err != nil {
		return State{Books: make(map[string]LocalBook)}, fmt.Errorf("parse state %q: %w", path, err)
	}
	if st.Books == nil {
		st.Books = make(map[string]LocalBook)
	}
	return st, nil
}

// SaveState atomically persists the JSON sync manifest.
func SaveState(path string, st State) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}

	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("write temp state: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace state file: %w", err)
	}
	return nil
}
