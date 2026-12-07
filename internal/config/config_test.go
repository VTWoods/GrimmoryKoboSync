package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadKoboModeDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	content := `
[grimmory]
base_url = "https://books.example.com/"
kobo_token = "abc123token"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}

	if cfg.Grimmory.BaseURL != "https://books.example.com" {
		t.Errorf("BaseURL = %q, want trailing slash trimmed", cfg.Grimmory.BaseURL)
	}
	if cfg.Grimmory.Mode != ModeKobo {
		t.Errorf("Mode = %q, want %q", cfg.Grimmory.Mode, ModeKobo)
	}
	if cfg.Sync.DownloadDir != "/mnt/onboard/Grimmory" {
		t.Errorf("DownloadDir = %q, want default", cfg.Sync.DownloadDir)
	}
	if !cfg.Wifi.RestoreWifiOff {
		t.Errorf("RestoreWifiOff = false, want true")
	}
}

func TestLoadRESTModeValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	content := `
[grimmory]
base_url = "http://192.168.1.50:6060"
mode = "rest"
username = "reader"
password = "secret"
shelves = ["Kobo", "Favorites"]

[sync]
delete_removed = true
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}
	if cfg.Grimmory.Mode != ModeREST {
		t.Errorf("Mode = %q, want %q", cfg.Grimmory.Mode, ModeREST)
	}
	if len(cfg.Grimmory.Shelves) != 2 {
		t.Errorf("Shelves = %v, want 2 items", cfg.Grimmory.Shelves)
	}
	if !cfg.Sync.DeleteRemoved {
		t.Errorf("DeleteRemoved = false, want true")
	}
}

func TestValidateErrors(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{
			name: "missing base_url",
			cfg:  Default(),
		},
		{
			name: "invalid scheme",
			cfg: func() Config {
				c := Default()
				c.Grimmory.BaseURL = "ftp://example.com"
				c.Grimmory.KoboToken = "tok"
				return c
			}(),
		},
		{
			name: "missing kobo token",
			cfg: func() Config {
				c := Default()
				c.Grimmory.BaseURL = "https://books.example.com"
				return c
			}(),
		},
		{
			name: "missing rest auth",
			cfg: func() Config {
				c := Default()
				c.Grimmory.BaseURL = "https://books.example.com"
				c.Grimmory.Mode = ModeREST
				return c
			}(),
		},
		{
			name: "unknown mode",
			cfg: func() Config {
				c := Default()
				c.Grimmory.BaseURL = "https://books.example.com"
				c.Grimmory.Mode = "opds"
				return c
			}(),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.Validate(); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}
