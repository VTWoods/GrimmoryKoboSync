package wifi

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/VTWoods/GrimmoryKoboSync/internal/config"
	"github.com/VTWoods/GrimmoryKoboSync/internal/nickel"
)

// ProbeFunc checks whether the remote server is currently reachable over the network.
type ProbeFunc func(ctx context.Context, addr string) bool

// Manager ensures Wi-Fi is connected and stays awake throughout the sync,
// restoring prior power-saving settings when Release is called.
type Manager struct {
	cfg       config.WifiConfig
	targetURL string
	nickel    nickel.Client
	logger    *slog.Logger
	probe     ProbeFunc

	mu           sync.Mutex
	acquired     bool
	released     bool
	hadForceWifi bool
	wasConnected bool
	stopKeepLive context.CancelFunc
	wg           sync.WaitGroup
}

// NewManager creates a Wi-Fi lifecycle manager targeting the given Grimmory base URL.
func NewManager(cfg config.WifiConfig, targetURL string, nc nickel.Client, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		cfg:       cfg,
		targetURL: targetURL,
		nickel:    nc,
		logger:    logger,
		probe:     defaultTCPProbe,
	}
}

// Acquire enables ForceWifiOn, connects Wi-Fi if needed, waits until the Grimmory
// server is reachable, and starts a background keepalive watchdog.
func (m *Manager) Acquire(ctx context.Context, netConnected <-chan struct{}) error {
	addr, err := targetAddress(m.targetURL)
	if err != nil {
		return err
	}

	m.mu.Lock()
	if m.acquired {
		m.mu.Unlock()
		return nil
	}
	m.hadForceWifi = readForceWifiSetting(m.cfg.KoboConfigPath)
	m.wasConnected = m.probe(ctx, addr)
	m.acquired = true
	m.mu.Unlock()

	m.logger.Info("acquiring Wi-Fi keepalive",
		"had_force_wifi", m.hadForceWifi,
		"was_connected", m.wasConnected,
		"target", addr,
	)

	// Always enable ForceWifiOn so Nickel's wireless watchdog does not drop Wi-Fi mid-sync.
	if err := m.nickel.ForceWifi("enable"); err != nil {
		m.logger.Warn("nsForceWifi(enable) failed; continuing", "error", err)
	}

	if !m.wasConnected {
		if err := m.nickel.SetAirplaneMode("disable"); err != nil {
			m.logger.Warn("wfmSetAirplaneMode(disable) failed; continuing", "error", err)
		}
		if err := m.nickel.ConnectWirelessSilently(); err != nil {
			m.Release()
			return fmt.Errorf("request wireless connection: %w", err)
		}

		if err := m.waitForConnectivity(ctx, addr, netConnected); err != nil {
			m.Release()
			return err
		}
	}

	keepCtx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	m.stopKeepLive = cancel
	m.mu.Unlock()

	m.wg.Add(1)
	go m.keepAliveLoop(keepCtx, addr)

	return nil
}

// Release stops the keepalive watchdog and restores prior Wi-Fi / ForceWifiOn settings.
// Safe to call multiple times.
func (m *Manager) Release() {
	m.mu.Lock()
	if !m.acquired || m.released {
		m.mu.Unlock()
		return
	}
	m.released = true
	cancel := m.stopKeepLive
	hadForce := m.hadForceWifi
	wasConn := m.wasConnected
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	m.wg.Wait()

	if !hadForce {
		m.logger.Info("restoring ForceWifiOn=false")
		if err := m.nickel.ForceWifi("disable"); err != nil {
			m.logger.Warn("nsForceWifi(disable) failed", "error", err)
		}
	}

	if !wasConn && m.cfg.RestoreWifiOff {
		m.logger.Info("Wi-Fi was offline before sync; restoring airplane mode")
		if err := m.nickel.SetAirplaneMode("enable"); err != nil {
			m.logger.Warn("wfmSetAirplaneMode(enable) failed", "error", err)
		}
	}
}

func (m *Manager) waitForConnectivity(ctx context.Context, addr string, netConnected <-chan struct{}) error {
	deadline := time.NewTimer(m.cfg.ConnectTimeout())
	defer deadline.Stop()

	poll := time.NewTicker(1500 * time.Millisecond)
	defer poll.Stop()

	retryAt := time.Now().Add(m.cfg.ConnectTimeout() / 2)
	retried := false

	for {
		if m.probe(ctx, addr) {
			m.logger.Info("network connectivity established", "target", addr)
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("timed out after %s waiting for Wi-Fi connection to %s", m.cfg.ConnectTimeout(), addr)
		case _, ok := <-netConnected:
			if !ok {
				netConnected = nil
			}
			// Give DHCP/DNS a moment and probe immediately on signal.
			if m.probe(ctx, addr) {
				m.logger.Info("network connectivity established after wmNetworkConnected", "target", addr)
				return nil
			}
		case <-poll.C:
			if !retried && time.Now().After(retryAt) {
				retried = true
				m.logger.Info("re-triggering silent wireless connect")
				_ = m.nickel.ConnectWirelessSilently()
			}
		}
	}
}

func (m *Manager) keepAliveLoop(ctx context.Context, addr string) {
	defer m.wg.Done()

	ticker := time.NewTicker(m.cfg.KeepAliveInterval())
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !m.probe(ctx, addr) {
				m.logger.Warn("Wi-Fi connectivity drop detected; re-enabling ForceWifi and reconnecting")
				_ = m.nickel.ForceWifi("enable")
				_ = m.nickel.ConnectWirelessSilently()
			}
		}
	}
}

func targetAddress(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid target URL %q", rawURL)
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return net.JoinHostPort(host, port), nil
}

func defaultTCPProbe(ctx context.Context, addr string) bool {
	dialer := net.Dialer{Timeout: 2 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// readForceWifiSetting parses Kobo eReader.conf to see if [DeveloperSettings] ForceWifiOn=true.
func readForceWifiSetting(path string) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	inDevSection := false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inDevSection = strings.EqualFold(line, "[DeveloperSettings]")
			continue
		}
		if !inDevSection {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(k), "ForceWifiOn") {
			return strings.EqualFold(strings.TrimSpace(v), "true")
		}
	}
	return false
}
