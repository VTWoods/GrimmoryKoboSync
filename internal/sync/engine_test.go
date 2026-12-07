package sync

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VTWoods/GrimmoryKoboSync/internal/config"
	"github.com/VTWoods/GrimmoryKoboSync/internal/grimmory"
	"github.com/VTWoods/GrimmoryKoboSync/internal/nickel"
	"github.com/VTWoods/GrimmoryKoboSync/internal/wifi"
)

type fakeAPI struct {
	catalog    grimmory.CatalogResult
	fetchErr   error
	downloadFn func(ctx context.Context, book grimmory.RemoteBook, dst io.Writer, onProgress grimmory.ProgressFunc) (int64, error)
	files      map[string]string
}

func (f *fakeAPI) FetchCatalog(ctx context.Context, syncToken string) (grimmory.CatalogResult, error) {
	if f.fetchErr != nil {
		return grimmory.CatalogResult{}, f.fetchErr
	}
	return f.catalog, nil
}

func (f *fakeAPI) Download(ctx context.Context, book grimmory.RemoteBook, dst io.Writer, onProgress grimmory.ProgressFunc) (int64, error) {
	if f.downloadFn != nil {
		return f.downloadFn(ctx, book, dst, onProgress)
	}
	data := f.files[book.ID]
	n, err := io.WriteString(dst, data)
	if onProgress != nil {
		onProgress(int64(n), int64(len(data)))
	}
	return int64(n), err
}

type fakeWifi struct {
	mu         sync.Mutex
	acquired   int
	released   int
	acquireErr error
}

func (w *fakeWifi) Acquire(ctx context.Context, netConnected <-chan struct{}) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.acquired++
	return w.acquireErr
}

func (w *fakeWifi) Release() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.released++
}

type spyNickel struct {
	nickel.DryRunClient
	mu             sync.Mutex
	dialogOpened   bool
	dialogClosed   bool
	openErr        error
	subErr         error
	rescanErr      error
	signalCh       chan nickel.SignalEvent
	progressEvents int
	rescanned      bool
	rescanFull     bool
	toasts         []string
	alerts         []string
}

func (s *spyNickel) OpenProgressDialog(title, body, cancelText string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.openErr != nil {
		return s.openErr
	}
	s.dialogOpened = true
	return nil
}

func (s *spyNickel) UpdateProgress(body string, min, max, val int, format string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.progressEvents++
	return nil
}

func (s *spyNickel) CloseProgressDialog() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dialogClosed = true
	return nil
}

func (s *spyNickel) Toast(durationMs int, title, body string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.toasts = append(s.toasts, title+": "+body)
	return nil
}

func (s *spyNickel) ShowAlert(title, body, acceptText string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alerts = append(s.alerts, title+": "+body)
	return nil
}

func (s *spyNickel) RescanBooks(full bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rescanErr != nil {
		return s.rescanErr
	}
	s.rescanned = true
	s.rescanFull = full
	return nil
}

func (s *spyNickel) SubscribeSignals(ctx context.Context) (<-chan nickel.SignalEvent, error) {
	if s.subErr != nil {
		return nil, s.subErr
	}
	if s.signalCh != nil {
		return s.signalCh, nil
	}
	return s.DryRunClient.SubscribeSignals(ctx)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestSanitizeAndBookDestination(t *testing.T) {
	got := SanitizePathComponent("  Dune:\x01 Messiah?\t / \"Special\"*  ")
	want := "Dune Messiah Special"
	if got != want {
		t.Errorf("SanitizePathComponent = %q, want %q", got, want)
	}
	if SanitizePathComponent("...") != "Unknown" {
		t.Errorf("expected dots-only component to return Unknown")
	}

	// Truncation beyond maxComponentRunes.
	long := strings.Repeat("a", 120)
	if len([]rune(SanitizePathComponent(long))) != maxComponentRunes {
		t.Errorf("expected truncation to %d runes", maxComponentRunes)
	}
	// Truncation ending in spaces/dots.
	dotsAfter := strings.Repeat(" ", 5) + strings.Repeat(".", 120)
	if SanitizePathComponent(dotsAfter) != "Unknown" {
		t.Errorf("expected dotsAfter -> Unknown")
	}

	// All formats + subdirByAuthor=false.
	for _, tc := range []struct {
		format, ext string
	}{
		{"kepub", ".kepub.epub"},
		{"epub", ".epub"},
		{"pdf", ".pdf"},
		{"cbz", ".cbz"},
		{"cbr", ".cbr"},
		{"other", ".epub"},
	} {
		dest := BookDestination("/books", false, grimmory.RemoteBook{Title: "Book", Author: "Auth", Format: tc.format})
		if dest != filepath.Join("/books", "Book"+tc.ext) {
			t.Errorf("dest(%s) = %q", tc.format, dest)
		}
	}
}

func TestStateLoadAndSaveErrors(t *testing.T) {
	dir := t.TempDir()

	// Bad JSON.
	badPath := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badPath, []byte("{bad"), 0o600); err != nil {
		t.Fatalf("write bad json: %v", err)
	}
	if _, err := LoadState(badPath); err == nil {
		t.Fatal("expected parse error")
	}

	// Null books map initialized to non-nil.
	nullPath := filepath.Join(dir, "null.json")
	if err := os.WriteFile(nullPath, []byte(`{"sync_token":"t1"}`), 0o600); err != nil {
		t.Fatalf("write null json: %v", err)
	}
	st, err := LoadState(nullPath)
	if err != nil || st.Books == nil || st.SyncToken != "t1" {
		t.Fatalf("LoadState(null) = %+v, %v", st, err)
	}

	// Read error when path is a directory.
	if _, err := LoadState(dir); err == nil {
		t.Fatal("expected error reading directory as state file")
	}

	// SaveState error when parent path is a file.
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	if err := SaveState(filepath.Join(blocker, "state.json"), st); err == nil {
		t.Fatal("expected SaveState mkdir error")
	}

	// SaveState error when target path is a non-empty directory (triggers os.Rename error).
	targetDir := filepath.Join(dir, "state-dir")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatalf("mkdir targetDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "keep"), []byte("1"), 0o600); err != nil {
		t.Fatalf("write keep: %v", err)
	}
	if err := SaveState(targetDir, st); err == nil {
		t.Fatal("expected SaveState rename error when destination is a directory")
	}

	// SaveState error when temp path (state.json.tmp) is a directory.
	tmpTarget := filepath.Join(dir, "state-write-err.json")
	if err := os.MkdirAll(tmpTarget+".tmp", 0o755); err != nil {
		t.Fatalf("mkdir tmpTarget.tmp: %v", err)
	}
	if err := SaveState(tmpTarget, st); err == nil {
		t.Fatal("expected SaveState temp write error")
	}
}

func TestEngineFullSyncRemoveRenameAndIncrementalSkip(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Grimmory.BaseURL = "https://books.example.com"
	cfg.Grimmory.KoboToken = "tok"
	cfg.Sync.DownloadDir = filepath.Join(dir, "Grimmory")
	cfg.Sync.StateFile = filepath.Join(dir, "state.json")
	cfg.Sync.DeleteRemoved = true
	cfg.Nickel.ProgressThrottleMs = 0
	cfg.Nickel.WaitForRescan = true

	// Seed corrupt state file to verify graceful fallback.
	_ = os.WriteFile(cfg.Sync.StateFile, []byte("{corrupt"), 0o600)

	api := &fakeAPI{
		catalog: grimmory.CatalogResult{
			IsFullSnapshot: true,
			NextSyncToken:  "sync-v1",
			Books: []grimmory.RemoteBook{
				{ID: "1", Title: "The Hobbit", Author: "J.R.R. Tolkien", Format: "kepub", DownloadURL: "https://books.example.com/1", Version: "v1"},
				{ID: "2", Title: "", Author: "Anon", Format: "epub", DownloadURL: "https://books.example.com/2", Version: "v1"},
			},
		},
		files: map[string]string{
			"1": "EPUB-BYTES",
			"2": "BOOK-TWO",
		},
	}

	sigCh := make(chan nickel.SignalEvent, 4)
	nc := &spyNickel{signalCh: sigCh}
	wk := &fakeWifi{}
	engine := NewEngine(cfg, api, nc, wk, discardLogger())

	// Emit network connected and done processing signals.
	sigCh <- nickel.SignalEvent{Type: nickel.SignalNetworkConnected}
	sigCh <- nickel.SignalEvent{Type: nickel.SignalDoneProcessing}

	sum, err := engine.Run(context.Background())
	if err != nil {
		t.Fatalf("Run 1 failed: %v", err)
	}
	if sum.Downloaded != 2 || !sum.Rescanned {
		t.Fatalf("unexpected Run 1 summary: %+v", sum)
	}

	expectedFile := filepath.Join(cfg.Sync.DownloadDir, "J.R.R. Tolkien", "The Hobbit.kepub.epub")
	data, err := os.ReadFile(expectedFile)
	if err != nil || string(data) != "EPUB-BYTES" {
		t.Fatalf("expected downloaded book at %s, got %q (err=%v)", expectedFile, string(data), err)
	}

	// Run 2: rename book 1 (version bump -> old file removed), mark book 2 removed, plus snapshot deletion.
	api.catalog = grimmory.CatalogResult{
		IsFullSnapshot: true,
		NextSyncToken:  "sync-v2",
		Books: []grimmory.RemoteBook{
			{ID: "1", Title: "The Hobbit Revised", Author: "J.R.R. Tolkien", Format: "kepub", DownloadURL: "https://books.example.com/1", Version: "v2"},
			{ID: "2", Title: "Gone", Removed: true},
		},
	}
	nc2 := &spyNickel{}
	cfg.Nickel.WaitForRescan = false
	engine2 := NewEngine(cfg, api, nc2, &fakeWifi{}, discardLogger())
	sum2, err := engine2.Run(context.Background())
	if err != nil {
		t.Fatalf("Run 2 failed: %v", err)
	}
	if sum2.Downloaded != 1 || sum2.Removed != 1 {
		t.Fatalf("Run 2 summary = %+v, want downloaded=1 removed=1", sum2)
	}
	if fileExists(expectedFile) {
		t.Errorf("expected old renamed file %s to be deleted", expectedFile)
	}

	// Run 3: empty snapshot removes remaining book 1.
	api.catalog = grimmory.CatalogResult{IsFullSnapshot: true, Books: nil}
	nc3 := &spyNickel{}
	engine3 := NewEngine(cfg, api, nc3, &fakeWifi{}, discardLogger())
	sum3, err := engine3.Run(context.Background())
	if err != nil || sum3.Removed != 1 {
		t.Fatalf("Run 3 = %+v, %v; want removed=1", sum3, err)
	}

	// Run 4: up to date -> skips rescan.
	nc4 := &spyNickel{}
	engine4 := NewEngine(cfg, api, nc4, &fakeWifi{}, discardLogger())
	sum4, err := engine4.Run(context.Background())
	if err != nil || sum4.Downloaded != 0 || sum4.Rescanned || nc4.rescanned {
		t.Fatalf("Run 4 = %+v, %v", sum4, err)
	}
	if len(nc4.toasts) == 0 || !strings.Contains(nc4.toasts[0], "up to date") {
		t.Errorf("expected up-to-date toast, got %v", nc4.toasts)
	}
}

func TestEngineErrorsAndCancellation(t *testing.T) {
	baseCfg := func(t *testing.T) config.Config {
		dir := t.TempDir()
		c := config.Default()
		c.Grimmory.BaseURL = "https://books.example.com"
		c.Grimmory.KoboToken = "tok"
		c.Sync.DownloadDir = filepath.Join(dir, "Grimmory")
		c.Sync.StateFile = filepath.Join(dir, "state.json")
		c.Nickel.ProgressThrottleMs = 50
		return c
	}

	// 1. Wi-Fi acquire failure + SubscribeSignals & OpenProgressDialog warnings.
	nc1 := &spyNickel{subErr: errors.New("sub err"), openErr: errors.New("dlg err")}
	wk1 := &fakeWifi{acquireErr: errors.New("no wifi")}
	if _, err := NewEngine(baseCfg(t), &fakeAPI{}, nc1, wk1, nil).Run(context.Background()); err == nil {
		t.Fatal("expected Wi-Fi acquire error")
	}
	if len(nc1.alerts) == 0 {
		t.Error("expected ShowAlert on Wi-Fi failure")
	}

	// 1b. Airplane mode enabled -> notifies user with dedicated alert.
	ncAir := &spyNickel{}
	wkAir := &fakeWifi{acquireErr: wifi.ErrAirplaneMode}
	if _, err := NewEngine(baseCfg(t), &fakeAPI{}, ncAir, wkAir, discardLogger()).Run(context.Background()); !errors.Is(err, wifi.ErrAirplaneMode) {
		t.Fatalf("expected ErrAirplaneMode, got %v", err)
	}
	if len(ncAir.alerts) == 0 || !strings.Contains(ncAir.alerts[0], "Airplane Mode Enabled") {
		t.Errorf("expected Airplane Mode alert, got %v", ncAir.alerts)
	}

	// 2. FetchCatalog failure.
	nc2 := &spyNickel{}
	api2 := &fakeAPI{fetchErr: errors.New("server down")}
	if _, err := NewEngine(baseCfg(t), api2, nc2, &fakeWifi{}, discardLogger()).Run(context.Background()); err == nil {
		t.Fatal("expected fetch catalog error")
	}
	if len(nc2.alerts) == 0 {
		t.Error("expected ShowAlert on catalog failure")
	}

	// 3. Download failure (non-cancel).
	nc3 := &spyNickel{}
	api3 := &fakeAPI{
		catalog: grimmory.CatalogResult{
			Books: []grimmory.RemoteBook{{ID: "1", Title: "Broken", Format: "epub", DownloadURL: "http://x/1"}},
		},
		downloadFn: func(ctx context.Context, book grimmory.RemoteBook, dst io.Writer, onProgress grimmory.ProgressFunc) (int64, error) {
			return 0, errors.New("connection reset")
		},
	}
	if _, err := NewEngine(baseCfg(t), api3, nc3, &fakeWifi{}, discardLogger()).Run(context.Background()); err == nil {
		t.Fatal("expected download error")
	}
	if len(nc3.alerts) == 0 {
		t.Error("expected ShowAlert on download failure")
	}

	// 4. Cancel mid-sync via dlgConfirmResult(0) after 1st book downloads -> rescans 1st book.
	sigCh := make(chan nickel.SignalEvent, 2)
	nc4 := &spyNickel{signalCh: sigCh, rescanErr: errors.New("rescan warn")}
	api4 := &fakeAPI{
		catalog: grimmory.CatalogResult{
			Books: []grimmory.RemoteBook{
				{ID: "1", Title: "First", Format: "epub", DownloadURL: "http://x/1"},
				{ID: "2", Title: "Second", Format: "epub", DownloadURL: "http://x/2"},
			},
		},
		downloadFn: func(ctx context.Context, book grimmory.RemoteBook, dst io.Writer, onProgress grimmory.ProgressFunc) (int64, error) {
			if book.ID == "1" {
				n, _ := io.WriteString(dst, "OK")
				if onProgress != nil {
					onProgress(1, 2)
					onProgress(2, 2) // hits throttle branch
				}
				sigCh <- nickel.SignalEvent{Type: nickel.SignalDialogResult, Result: 0}
				time.Sleep(30 * time.Millisecond)
				return int64(n), nil
			}
			return 0, context.Canceled
		},
	}
	sum4, err := NewEngine(baseCfg(t), api4, nc4, &fakeWifi{}, discardLogger()).Run(context.Background())
	if !errors.Is(err, context.Canceled) || !sum4.Cancelled || sum4.Downloaded != 1 {
		t.Fatalf("cancel test got sum=%+v err=%v", sum4, err)
	}

	// 5. Pre-cancelled context before Wi-Fi -> handleRunError cancel branch.
	ctx5, cancel5 := context.WithCancel(context.Background())
	cancel5()
	nc5 := &spyNickel{}
	wk5 := &fakeWifi{acquireErr: context.Canceled}
	sum5, err := NewEngine(baseCfg(t), &fakeAPI{}, nc5, wk5, discardLogger()).Run(ctx5)
	if !errors.Is(err, context.Canceled) || !sum5.Cancelled {
		t.Fatalf("pre-cancel got sum=%+v err=%v", sum5, err)
	}

	// 6. fileExists empty path.
	if fileExists("") {
		t.Error("fileExists(\"\") = true, want false")
	}
}
