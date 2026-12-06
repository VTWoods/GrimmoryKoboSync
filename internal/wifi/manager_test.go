package wifi

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/VTWoods/GrimmoryKoboSync/internal/config"
	"github.com/VTWoods/GrimmoryKoboSync/internal/nickel"
)

type recordingNickel struct {
	nickel.DryRunClient
	mu    sync.Mutex
	calls []string
}

func (r *recordingNickel) record(call string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *recordingNickel) ForceWifi(action string) error {
	r.record("ForceWifi:" + action)
	return nil
}

func (r *recordingNickel) SetAirplaneMode(action string) error {
	r.record("Airplane:" + action)
	return nil
}

func (r *recordingNickel) ConnectWirelessSilently() error {
	r.record("ConnectSilently")
	return nil
}

func TestReadForceWifiSetting(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "Kobo eReader.conf")
	content := `
[ApplicationPreferences]
CurrentLocale=en_US

[DeveloperSettings]
EnableDebugServices=true
ForceWifiOn=true
`
	if err := os.WriteFile(confPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write conf: %v", err)
	}

	if !readForceWifiSetting(confPath) {
		t.Fatalf("expected ForceWifiOn=true to be detected")
	}
}

func TestAcquireAndReleaseWhenInitiallyOffline(t *testing.T) {
	nc := &recordingNickel{}
	cfg := config.WifiConfig{
		ConnectTimeoutSeconds:    5,
		KeepAliveIntervalSeconds: 60,
		RestoreWifiOff:           true,
		KoboConfigPath:           filepath.Join(t.TempDir(), "missing.conf"),
	}

	mgr := NewManager(cfg, "https://books.example.com", nc, nil)
	attempts := 0
	mgr.probe = func(ctx context.Context, addr string) bool {
		attempts++
		// First check (initial state) is offline; subsequent check after connect succeeds.
		return attempts >= 2
	}

	netCh := make(chan struct{}, 1)
	if err := mgr.Acquire(context.Background(), netCh); err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	mgr.Release()
	// Verify idempotency.
	mgr.Release()

	want := []string{
		"ForceWifi:enable",
		"Airplane:disable",
		"ConnectSilently",
		"ForceWifi:disable",
		"Airplane:enable",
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
		ConnectTimeoutSeconds:    5,
		KeepAliveIntervalSeconds: 60,
		RestoreWifiOff:           true,
		KoboConfigPath:           confPath,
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
