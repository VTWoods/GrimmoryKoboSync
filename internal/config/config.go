package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	ModeKobo = "kobo"
	ModeREST = "rest"

	DefaultConfigPath = "/mnt/onboard/.adds/grimmory-sync/config.yaml"
)

// Config holds all configuration options for GrimmoryKoboSync.
type Config struct {
	Grimmory GrimmoryConfig `yaml:"grimmory"`
	Sync     SyncConfig     `yaml:"sync"`
	Wifi     WifiConfig     `yaml:"wifi"`
	Nickel   NickelConfig   `yaml:"nickel"`
}

// GrimmoryConfig controls how GrimmoryKoboSync connects to and authenticates with Grimmory.
type GrimmoryConfig struct {
	BaseURL            string   `yaml:"base_url"`
	Mode               string   `yaml:"mode"`
	KoboToken          string   `yaml:"kobo_token"`
	Username           string   `yaml:"username"`
	Password           string   `yaml:"password"`
	APIToken           string   `yaml:"api_token"`
	Shelves            []string `yaml:"shelves"`
	InsecureSkipVerify bool     `yaml:"insecure_skip_verify"`
	HTTPTimeoutSeconds int      `yaml:"http_timeout_seconds"`
}

// SyncConfig controls local storage, manifest tracking, and file sync behavior.
type SyncConfig struct {
	DownloadDir    string `yaml:"download_dir"`
	StateFile      string `yaml:"state_file"`
	LogFile        string `yaml:"log_file"`
	LockFile       string `yaml:"lock_file"`
	SubdirByAuthor bool   `yaml:"subdir_by_author"`
	DeleteRemoved  bool   `yaml:"delete_removed"`
	PreferKepub    bool   `yaml:"prefer_kepub"`
}

// WifiConfig controls how Wi-Fi is enabled and restored.
type WifiConfig struct {
	ConnectTimeoutSeconds int    `yaml:"connect_timeout_seconds"`
	KoboConfigPath        string `yaml:"kobo_config_path"`
}

// NickelConfig controls NickelDBus UI feedback and post-sync library scanning.
type NickelConfig struct {
	FullRescan         bool `yaml:"full_rescan"`
	WaitForRescan      bool `yaml:"wait_for_rescan"`
	ToastDurationMs    int  `yaml:"toast_duration_ms"`
	ProgressThrottleMs int  `yaml:"progress_throttle_ms"`
}

// Default returns a Config populated with safe defaults for Kobo devices.
func Default() Config {
	return Config{
		Grimmory: GrimmoryConfig{
			Mode:               ModeKobo,
			HTTPTimeoutSeconds: 120,
		},
		Sync: SyncConfig{
			DownloadDir:    "/mnt/onboard/Grimmory",
			StateFile:      "/mnt/onboard/.adds/grimmory-sync/state.json",
			LogFile:        "/mnt/onboard/.adds/grimmory-sync/sync.log",
			LockFile:       "/tmp/grimmory-kobo-sync.lock",
			SubdirByAuthor: true,
			DeleteRemoved:  false,
			PreferKepub:    true,
		},
		Wifi: WifiConfig{
			ConnectTimeoutSeconds: 45,
			KoboConfigPath:        "/mnt/onboard/.kobo/Kobo/Kobo eReader.conf",
		},
		Nickel: NickelConfig{
			FullRescan:         false,
			WaitForRescan:      false,
			ToastDurationMs:    3500,
			ProgressThrottleMs: 400,
		},
	}
}

// Load reads, parses, and validates a YAML configuration file.
func Load(path string) (Config, error) {
	cfg := Default()

	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read config %q: %w", path, err)
	}

	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config %q: %w", path, err)
	}

	cfg.normalize()
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}

	return cfg, nil
}

func (c *Config) normalize() {
	c.Grimmory.BaseURL = strings.TrimRight(strings.TrimSpace(c.Grimmory.BaseURL), "/")
	c.Grimmory.Mode = strings.ToLower(strings.TrimSpace(c.Grimmory.Mode))
	if c.Grimmory.Mode == "" {
		c.Grimmory.Mode = ModeKobo
	}
	c.Grimmory.KoboToken = strings.TrimSpace(c.Grimmory.KoboToken)
	c.Grimmory.APIToken = strings.TrimSpace(c.Grimmory.APIToken)
	c.Grimmory.Username = strings.TrimSpace(c.Grimmory.Username)
}

// Validate checks that required fields are present and well-formed.
func (c Config) Validate() error {
	if c.Grimmory.BaseURL == "" {
		return errors.New("grimmory.base_url is required")
	}
	u, err := url.Parse(c.Grimmory.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("grimmory.base_url %q must be a valid http or https URL", c.Grimmory.BaseURL)
	}

	switch c.Grimmory.Mode {
	case ModeKobo:
		// base_url may already include /api/kobo/<token> as provided by Grimmory;
		// kobo_token is optional when the full URL is given.
	case ModeREST:
		if c.Grimmory.APIToken == "" && (c.Grimmory.Username == "" || c.Grimmory.Password == "") {
			return errors.New("grimmory.api_token or grimmory.username+password is required when grimmory.mode is \"rest\"")
		}
	default:
		return fmt.Errorf("unsupported grimmory.mode %q (expected %q or %q)", c.Grimmory.Mode, ModeKobo, ModeREST)
	}

	if strings.TrimSpace(c.Sync.DownloadDir) == "" {
		return errors.New("sync.download_dir is required")
	}
	if strings.TrimSpace(c.Sync.StateFile) == "" {
		return errors.New("sync.state_file is required")
	}
	if c.Grimmory.HTTPTimeoutSeconds <= 0 {
		return errors.New("grimmory.http_timeout_seconds must be positive")
	}
	if c.Wifi.ConnectTimeoutSeconds <= 0 {
		return errors.New("wifi.connect_timeout_seconds must be positive")
	}
	return nil
}

// HTTPTimeout returns the configured HTTP client timeout duration.
func (c GrimmoryConfig) HTTPTimeout() time.Duration {
	return time.Duration(c.HTTPTimeoutSeconds) * time.Second
}

// ConnectTimeout returns the configured Wi-Fi connection wait timeout.
func (c WifiConfig) ConnectTimeout() time.Duration {
	return time.Duration(c.ConnectTimeoutSeconds) * time.Second
}

// ProgressThrottle returns the minimum delay between progress UI updates.
func (c NickelConfig) ProgressThrottle() time.Duration {
	if c.ProgressThrottleMs <= 0 {
		return 0
	}
	return time.Duration(c.ProgressThrottleMs) * time.Millisecond
}
