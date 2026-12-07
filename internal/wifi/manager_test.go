package wifi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VTWoods/GrimmoryKoboSync/internal/config"
	"github.com/VTWoods/GrimmoryKoboSync/internal/nickel"
)

type recordingNickel struct {
	nickel.DryRunClient
	mu         sync.Mutex
	calls      []string
	forceErr   error
	connectErr error
}

func (r *recordingNickel) record(call string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *recordingNickel) ForceWifi(action string) error {
	r.record("ForceWifi:" + action)
	return r.forceErr
}

func (r *recordingNickel) SetAirplaneMode(action string) error {
	r.record("Airplane:" + action)
	return nil
}

func (r *recordingNickel) ConnectWirelessSilently() error {
	r.record("ConnectSilently")
	return r.connectErr
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestReadKoboSettings(t *testing.T) {
	if readForceWifiSetting("") {
		t.Fatal("expected empty path to return false")
	}

	dir := t.TempDir()
	confPath := filepath.Join(dir, "Kobo eReader.conf")
	content := `
# comment
; semicolon comment
[ApplicationPreferences]
CurrentLocale=en_US
AIRPLANE_MODE=true
ForceWifiOn=true

[DeveloperSettings]
malformedline
EnableDebugServices=true
ForceWifiOn=true
`
	if err := os.WriteFile(confPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write conf: %v", err)
	}
	if !readForceWifiSetting(confPath) {
		t.Fatalf("expected ForceWifiOn=true to be detected")
	}
	if !readAirplaneModeSetting(confPath) {
		t.Fatalf("expected AIRPLANE_MODE=true to be detected")
	}

	// Present section without matching key.
	confPath2 := filepath.Join(dir, "Kobo2.conf")
	if err := os.WriteFile(confPath2, []byte("[DeveloperSettings]\nOther=1\n"), 0o600); err != nil {
		t.Fatalf("write conf2: %v", err)
	}
	if readForceWifiSetting(confPath2) {
		t.Fatalf("expected false when key absent")
	}
	if readAirplaneModeSetting(confPath2) {
		t.Fatalf("expected false when airplane mode absent")
	}
}

func TestAcquireFailsWhenAirplaneModeEnabled(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "Kobo eReader.conf")
	if err := os.WriteFile(confPath, []byte("[ApplicationPreferences]\nAIRPLANE_MODE=true\n"), 0o600); err != nil {
		t.Fatalf("write conf: %v", err)
	}

	nc := &recordingNickel{}
	cfg := config.WifiConfig{
		ConnectTimeoutSeconds: 5,
		KoboConfigPath:        confPath,
	}

	mgr := NewManager(cfg, "https://books.example.com", nc, discardLogger())
	err := mgr.Acquire(context.Background(), nil)
	if !errors.Is(err, ErrAirplaneMode) {
		t.Fatalf("Acquire() error = %v, want ErrAirplaneMode", err)
	}
	if len(nc.calls) != 0 {
		t.Fatalf("expected no NickelDBus Wi-Fi/airplane calls when airplane mode is on, got %v", nc.calls)
	}
}

func TestAcquireAndReleaseWhenInitiallyOffline(t *testing.T) {
	nc := &recordingNickel{}
	cfg := config.WifiConfig{
		ConnectTimeoutSeconds: 5,
		KoboConfigPath:        filepath.Join(t.TempDir(), "missing.conf"),
	}

	mgr := NewManager(cfg, "https://books.example.com", nc, discardLogger())
	var attempts atomic.Int32
	mgr.probe = func(ctx context.Context, addr string) bool {
		return attempts.Add(1) >= 2
	}

	netCh := make(chan struct{}, 1)
	if err := mgr.Acquire(context.Background(), netCh); err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	// Second Acquire is a no-op.
	if err := mgr.Acquire(context.Background(), netCh); err != nil {
		t.Fatalf("second Acquire failed: %v", err)
	}
	mgr.Release()
	// Verify idempotency.
	mgr.Release()

	want := []string{
		"ForceWifi:enable",
		"ConnectSilently",
		"ForceWifi:disable",
	}
	if len(nc.calls) != len(want) {
		t.Fatalf("calls = %v, want %v", nc.calls, want)
	}
	for i := range want {
		if nc.calls[i] != want[i] {
			t.Errorf("call[%d] = %q, want %q", i, nc.calls[i], want[i])
		}
	}
}

func TestAcquirePreservesPreExistingForceWifiAndOnlineState(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "Kobo eReader.conf")
	if err := os.WriteFile(confPath, []byte("[DeveloperSettings]\nForceWifiOn=true\n"), 0o600); err != nil {
		t.Fatalf("write conf: %v", err)
	}

	nc := &recordingNickel{}
	cfg := config.WifiConfig{
		ConnectTimeoutSeconds: 5,
		KoboConfigPath:        confPath,
	}

	mgr := NewManager(cfg, "http://192.168.1.5:6060", nc, nil)
	mgr.probe = func(ctx context.Context, addr string) bool { return true }

	if err := mgr.Acquire(context.Background(), nil); err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	mgr.Release()

	want := []string{"ForceWifi:enable"}
	if len(nc.calls) != len(want) || nc.calls[0] != want[0] {
		t.Fatalf("calls = %v, want %v", nc.calls, want)
	}
}

func TestAcquireErrorsAndSignalWait(t *testing.T) {
	// Invalid URL.
	mgrBadURL := NewManager(config.Default().Wifi, "://bad", &recordingNickel{}, discardLogger())
	if err := mgrBadURL.Acquire(context.Background(), nil); err == nil {
		t.Fatal("expected error for invalid URL")
	}

	// ConnectWirelessSilently error releases ForceWifi.
	ncErr := &recordingNickel{
		forceErr:   errors.New("warn force"),
		connectErr: errors.New("connect failed"),
	}
	cfg := config.WifiConfig{
		ConnectTimeoutSeconds: 2,
	}
	mgrErr := NewManager(cfg, "http://books.local", ncErr, discardLogger())
	mgrErr.probe = func(ctx context.Context, addr string) bool { return false }
	if err := mgrErr.Acquire(context.Background(), nil); err == nil {
		t.Fatal("expected connect error")
	}

	// Signal-driven connectivity.
	ncSig := &recordingNickel{}
	mgrSig := NewManager(cfg, "http://books.local", ncSig, discardLogger())
	var online atomic.Bool
	mgrSig.probe = func(ctx context.Context, addr string) bool {
		return online.Load()
	}

	netCh := make(chan struct{}, 2)
	go func() {
		time.Sleep(50 * time.Millisecond)
		online.Store(true)
		netCh <- struct{}{}
	}()
	if err := mgrSig.Acquire(context.Background(), netCh); err != nil {
		t.Fatalf("Acquire with signal failed: %v", err)
	}
	mgrSig.Release()
}

func TestWaitForConnectivityCancelAndTimeout(t *testing.T) {
	cfg := config.WifiConfig{
		ConnectTimeoutSeconds: 2,
	}

	// Cancelled context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mgrCancel := NewManager(cfg, "https://books.example.com", &recordingNickel{}, discardLogger())
	mgrCancel.probe = func(ctx context.Context, addr string) bool { return false }
	if err := mgrCancel.Acquire(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Closed signal channel + poll retry + timeout.
	closedCh := make(chan struct{})
	close(closedCh)
	ncTimeout := &recordingNickel{}
	mgrTimeout := NewManager(cfg, "https://books.example.com", ncTimeout, discardLogger())
	mgrTimeout.probe = func(ctx context.Context, addr string) bool { return false }
	if err := mgrTimeout.Acquire(context.Background(), closedCh); err == nil {
		t.Fatal("expected timeout error")
	}
}

func TestTargetAddressAndDefaultTCPProbe(t *testing.T) {
	if addr, err := targetAddress("http://example.com/path"); err != nil || addr != "example.com:80" {
		t.Errorf("http targetAddress = %q, %v", addr, err)
	}
	if addr, err := targetAddress("https://example.com"); err != nil || addr != "example.com:443" {
		t.Errorf("https targetAddress = %q, %v", addr, err)
	}
	if addr, err := targetAddress("http://127.0.0.1:6060"); err != nil || addr != "127.0.0.1:6060" {
		t.Errorf("explicit port targetAddress = %q, %v", addr, err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	if !defaultTCPProbe(context.Background(), addr) {
		t.Fatalf("expected defaultTCPProbe to succeed for %s", addr)
	}
	_ = ln.Close()
	if defaultTCPProbe(context.Background(), addr) {
		t.Fatalf("expected defaultTCPProbe to fail after close for %s", addr)
	}
}
