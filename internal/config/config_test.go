package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadKoboModeDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
grimmory:
  base_url: "https://books.example.com/api/kobo/abc123token/"
  mode: ""
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load returned error: %v", err)
	}

	if cfg.Grimmory.BaseURL != "https://books.example.com/api/kobo/abc123token" {
		t.Errorf("BaseURL = %q, want trailing slash trimmed", cfg.Grimmory.BaseURL)
	}
	if cfg.Grimmory.Mode != ModeKobo {
		t.Errorf("Mode = %q, want %q", cfg.Grimmory.Mode, ModeKobo)
	}
	if cfg.Sync.DownloadDir != "/mnt/onboard/Grimmory" {
		t.Errorf("DownloadDir = %q, want default", cfg.Sync.DownloadDir)
	}
}

func TestLoadRESTModeValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
grimmory:
  base_url: "http://192.168.1.50:6060"
  mode: "REST"
  username: "reader"
  password: "secret"
  shelves:
    - "Kobo"
    - "Favorites"

sync:
  delete_removed: true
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

func TestLoadErrors(t *testing.T) {
	// Missing file.
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("expected error for missing file")
	}

	// Invalid YAML syntax.
	dir := t.TempDir()
	badYAML := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(badYAML, []byte("grimmory:\n  base_url: [unterminated\n"), 0o600); err != nil {
		t.Fatalf("write bad yaml: %v", err)
	}
	if _, err := Load(badYAML); err == nil {
		t.Fatal("expected parse error for invalid YAML")
	}

	// Validation failure via Load.
	invalidCfg := filepath.Join(dir, "invalid.yaml")
	if err := os.WriteFile(invalidCfg, []byte("grimmory:\n  base_url: \"\"\n"), 0o600); err != nil {
		t.Fatalf("write invalid config: %v", err)
	}
	if _, err := Load(invalidCfg); err == nil {
		t.Fatal("expected validation error from Load")
	}
}

func TestValidateErrors(t *testing.T) {
	validBase := func() Config {
		c := Default()
		c.Grimmory.BaseURL = "https://books.example.com"
		c.Grimmory.KoboToken = "tok"
		return c
	}

	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"missing base_url", func(c *Config) { c.Grimmory.BaseURL = "" }},
		{"invalid scheme", func(c *Config) { c.Grimmory.BaseURL = "ftp://example.com" }},
		{"missing rest auth", func(c *Config) { c.Grimmory.Mode = ModeREST; c.Grimmory.APIToken = ""; c.Grimmory.Username = "" }},
		{"unknown mode", func(c *Config) { c.Grimmory.Mode = "opds" }},
		{"empty download_dir", func(c *Config) { c.Sync.DownloadDir = "   " }},
		{"empty state_file", func(c *Config) { c.Sync.StateFile = "" }},
		{"non-positive http timeout", func(c *Config) { c.Grimmory.HTTPTimeoutSeconds = 0 }},
		{"non-positive connect timeout", func(c *Config) { c.Wifi.ConnectTimeoutSeconds = -1 }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validBase()
			tc.mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestDurationHelpers(t *testing.T) {
	cfg := Default()
	if got := cfg.Grimmory.HTTPTimeout(); got != 120*time.Second {
		t.Errorf("HTTPTimeout = %v, want 120s", got)
	}
	if got := cfg.Wifi.ConnectTimeout(); got != 45*time.Second {
		t.Errorf("ConnectTimeout = %v, want 45s", got)
	}
	if got := cfg.Nickel.ProgressThrottle(); got != 400*time.Millisecond {
		t.Errorf("ProgressThrottle = %v, want 400ms", got)
	}

	cfg.Nickel.ProgressThrottleMs = 0
	if got := cfg.Nickel.ProgressThrottle(); got != 0 {
		t.Errorf("ProgressThrottle(0) = %v, want 0", got)
	}
}
