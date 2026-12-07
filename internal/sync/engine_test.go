package sync

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/VTWoods/GrimmoryKoboSync/internal/config"
	"github.com/VTWoods/GrimmoryKoboSync/internal/grimmory"
	"github.com/VTWoods/GrimmoryKoboSync/internal/nickel"
)

type fakeAPI struct {
	catalog grimmory.CatalogResult
	files   map[string]string
}

func (f *fakeAPI) FetchCatalog(ctx context.Context, syncToken string) (grimmory.CatalogResult, error) {
	return f.catalog, nil
}

func (f *fakeAPI) Download(ctx context.Context, book grimmory.RemoteBook, dst io.Writer, onProgress grimmory.ProgressFunc) (int64, error) {
	data := f.files[book.ID]
	n, err := io.WriteString(dst, data)
	if onProgress != nil {
		onProgress(int64(n), int64(len(data)))
	}
	return int64(n), err
}

type fakeWifi struct {
	mu       sync.Mutex
	acquired int
	released int
}

func (w *fakeWifi) Acquire(ctx context.Context, netConnected <-chan struct{}) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.acquired++
	return nil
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
	progressEvents int
	rescanned      bool
	rescanFull     bool
	toasts         []string
}

func (s *spyNickel) OpenProgressDialog(title, body, cancelText string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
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

func (s *spyNickel) RescanBooks(full bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rescanned = true
	s.rescanFull = full
	return nil
}

func TestSanitizePathComponent(t *testing.T) {
	got := SanitizePathComponent(`  Dune: Messiah? / "Special"*  `)
	want := "Dune Messiah Special"
	if got != want {
		t.Errorf("SanitizePathComponent = %q, want %q", got, want)
	}
	if SanitizePathComponent("...") != "Unknown" {
		t.Errorf("expected dots-only component to return Unknown")
	}
}

func TestEngineFullSyncAndIncrementalSkip(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Grimmory.BaseURL = "https://books.example.com"
	cfg.Grimmory.KoboToken = "tok"
	cfg.Sync.DownloadDir = filepath.Join(dir, "Grimmory")
	cfg.Sync.StateFile = filepath.Join(dir, "state.json")
	cfg.Sync.DeleteRemoved = true
	cfg.Nickel.ProgressThrottleMs = 0

	api := &fakeAPI{
		catalog: grimmory.CatalogResult{
			IsFullSnapshot: true,
			NextSyncToken:  "sync-v1",
			Books: []grimmory.RemoteBook{
				{
					ID:          "1",
					Title:       "The Hobbit",
					Author:      "J.R.R. Tolkien",
					Format:      "kepub",
					DownloadURL: "https://books.example.com/1",
					Version:     "v1",
				},
			},
		},
		files: map[string]string{
			"1": "EPUB-BYTES",
		},
	}

	nc := &spyNickel{}
	wk := &fakeWifi{}
	engine := NewEngine(cfg, api, nc, wk, nil)

	// Run 1: downloads 1 book and triggers rescan.
	sum, err := engine.Run(context.Background())
	if err != nil {
		t.Fatalf("Run 1 failed: %v", err)
	}
	if sum.Downloaded != 1 || !sum.Rescanned {
		t.Fatalf("unexpected Run 1 summary: %+v", sum)
	}
	if wk.acquired != 1 || wk.released == 0 {
		t.Errorf("wifi lifecycle mismatch: acquired=%d released=%d", wk.acquired, wk.released)
	}
	if !nc.dialogOpened || !nc.dialogClosed || !nc.rescanned || nc.progressEvents == 0 {
		t.Errorf("nickel UI mismatch: opened=%v closed=%v rescanned=%v progress=%d",
			nc.dialogOpened, nc.dialogClosed, nc.rescanned, nc.progressEvents)
	}

	expectedFile := filepath.Join(cfg.Sync.DownloadDir, "J.R.R. Tolkien", "The Hobbit.kepub.epub")
	data, err := os.ReadFile(expectedFile)
	if err != nil || string(data) != "EPUB-BYTES" {
		t.Fatalf("expected downloaded book at %s, got %q (err=%v)", expectedFile, string(data), err)
	}

	// Run 2: same catalog -> skips download and skips rescan.
	nc2 := &spyNickel{}
	wk2 := &fakeWifi{}
	engine2 := NewEngine(cfg, api, nc2, wk2, nil)
	sum2, err := engine2.Run(context.Background())
	if err != nil {
		t.Fatalf("Run 2 failed: %v", err)
	}
	if sum2.Downloaded != 0 || sum2.Rescanned || nc2.rescanned {
		t.Fatalf("expected Run 2 to skip download & rescan, got %+v", sum2)
	}
	if len(nc2.toasts) == 0 || !strings.Contains(nc2.toasts[0], "up to date") {
		t.Errorf("expected up-to-date toast, got %v", nc2.toasts)
	}
}
