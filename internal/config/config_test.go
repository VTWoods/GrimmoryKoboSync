package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadOPDSDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	content := `
[grimmory]
opds_url = "https://books.example.com/api/v1/opds"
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

	if cfg.Grimmory.OPDSURL != "https://books.example.com/api/v1/opds" {
		t.Errorf("OPDSURL = %q, want expected URL", cfg.Grimmory.OPDSURL)
	}
	if len(cfg.Grimmory.Shelves) != 2 {
		t.Errorf("Shelves = %v, want 2 items", cfg.Grimmory.Shelves)
	}
	if cfg.Sync.DownloadDir != "/mnt/onboard/Grimmory" {
		t.Errorf("DownloadDir = %q, want default", cfg.Sync.DownloadDir)
	}
	if !cfg.Sync.DeleteRemoved {
		t.Errorf("DeleteRemoved = false, want true")
	}
	if !cfg.Wifi.RestoreWifiOff {
		t.Errorf("RestoreWifiOff = false, want true")
	}
}

func TestValidateErrors(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{
			name: "missing opds_url",
			cfg:  Default(),
		},
		{
			name: "invalid scheme",
			cfg: func() Config {
				c := Default()
				c.Grimmory.OPDSURL = "ftp://example.com/opds"
				return c
			}(),
		},
		{
			name: "missing host",
			cfg: func() Config {
				c := Default()
				c.Grimmory.OPDSURL = "https:///api/v1/opds"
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
