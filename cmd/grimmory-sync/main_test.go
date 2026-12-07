package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/VTWoods/GrimmoryKoboSync/internal/nickel"
)

func writeTestConfig(t *testing.T, dir, baseURL string) string {
	t.Helper()
	cfgPath := filepath.Join(dir, "config.yaml")
	content := fmt.Sprintf(`
grimmory:
  base_url: %q
  mode: "kobo"
  kobo_token: "tok"
sync:
  download_dir: %q
  state_file: %q
  log_file: %q
  lock_file: %q
`, baseURL,
		filepath.Join(dir, "books"),
		filepath.Join(dir, "state.json"),
		filepath.Join(dir, "sync.log"),
		filepath.Join(dir, "sync.lock"),
	)
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return cfgPath
}

func TestRunFlagsAndConfigErrors(t *testing.T) {
	origFactory := newNickelClient
	defer func() { newNickelClient = origFactory }()
	newNickelClient = func() (nickel.Client, error) { return &nickel.DryRunClient{}, nil }

	if code := run([]string{"-version"}); code != 0 {
		t.Fatalf("-version exit code = %d, want 0", code)
	}
	if code := run([]string{"-unknown-flag"}); code != 2 {
		t.Fatalf("bad flag exit code = %d, want 2", code)
	}
	if code := run([]string{"-config", filepath.Join(t.TempDir(), "missing.yaml")}); code != 1 {
		t.Fatalf("missing config exit code = %d, want 1", code)
	}
}

func TestRunEndToEndDryRunAndDBusFactory(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/kobo/tok/v1/library/sync":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"NewEntitlement": map[string]any{
						"BookEntitlement": map[string]any{"Id": "1", "LastModified": "v1"},
						"BookMetadata": map[string]any{
							"Title":        "Test Book",
							"Contributors": []string{"Test Author"},
							"DownloadUrls": []map[string]any{{"Format": "KEPUB", "Url": srv.URL + "/dl/1"}},
						},
					},
				},
			})
		case "/dl/1":
			_, _ = w.Write([]byte("BOOKDATA"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	cfgPath := writeTestConfig(t, dir, srv.URL)

	// Dry-run end-to-end.
	if code := run([]string{"-config", cfgPath, "-dry-run"}); code != 0 {
		t.Fatalf("dry-run exit code = %d, want 0", code)
	}

	// Non-dry-run with injected Nickel client.
	origFactory := newNickelClient
	defer func() { newNickelClient = origFactory }()

	newNickelClient = func() (nickel.Client, error) { return nil, errors.New("dbus unavailable") }
	if code := run([]string{"-config", cfgPath}); code != 1 {
		t.Fatalf("dbus failure exit code = %d, want 1", code)
	}

	newNickelClient = func() (nickel.Client, error) { return &nickel.DryRunClient{}, nil }
	if code := run([]string{"-config", cfgPath}); code != 0 {
		t.Fatalf("normal run exit code = %d, want 0", code)
	}

	// Sync failure path (server returns 500).
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "fail", http.StatusInternalServerError)
	}))
	defer errSrv.Close()
	errCfg := writeTestConfig(t, t.TempDir(), errSrv.URL)
	if code := run([]string{"-config", errCfg, "-dry-run"}); code != 1 {
		t.Fatalf("sync error exit code = %d, want 1", code)
	}
}

func TestLockContentionAndLoggerTruncation(t *testing.T) {
	dir := t.TempDir()

	// Empty lock path is a no-op.
	unlockEmpty, ok, err := acquireLock("")
	if err != nil || !ok {
		t.Fatalf("empty lock = %v, %v", ok, err)
	}
	unlockEmpty()

	// Acquire lock, verify second acquire reports locked=false, and run() exits 0.
	lockPath := filepath.Join(dir, "sync.lock")
	unlock, ok, err := acquireLock(lockPath)
	if err != nil || !ok {
		t.Fatalf("first lock = %v, %v", ok, err)
	}
	defer unlock()

	if _, ok2, err2 := acquireLock(lockPath); err2 != nil || ok2 {
		t.Fatalf("second lock = %v, %v; want false, nil", ok2, err2)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	cfgPath := writeTestConfig(t, dir, srv.URL)
	if code := run([]string{"-config", cfgPath, "-dry-run"}); code != 0 {
		t.Fatalf("locked run exit code = %d, want 0", code)
	}

	// Lockfile error when parent path is a regular file.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	badLockCfg := filepath.Join(dir, "badlock.yaml")
	if err := os.WriteFile(badLockCfg, []byte(fmt.Sprintf(`
grimmory:
  base_url: %q
  mode: "kobo"
  kobo_token: "tok"
sync:
  download_dir: %q
  state_file: %q
  log_file: ""
  lock_file: %q
`, srv.URL, filepath.Join(dir, "b"), filepath.Join(dir, "s.json"), filepath.Join(blocker, "sync.lock"))), 0o600); err != nil {
		t.Fatalf("write badlock config: %v", err)
	}
	if code := run([]string{"-config", badLockCfg, "-dry-run"}); code != 1 {
		t.Fatalf("bad lock exit code = %d, want 1", code)
	}

	// Oversized log file is truncated on setupLogger.
	logPath := filepath.Join(dir, "big.log")
	if err := os.WriteFile(logPath, make([]byte, 600*1024), 0o644); err != nil {
		t.Fatalf("write big log: %v", err)
	}
	logger, closeLog := setupLogger(logPath)
	logger.Info("fresh entry")
	closeLog()

	info, err := os.Stat(logPath)
	if err != nil || info.Size() > 1024 {
		t.Fatalf("expected truncated log, size=%d err=%v", info.Size(), err)
	}
}
