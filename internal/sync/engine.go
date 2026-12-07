package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/VTWoods/GrimmoryKoboSync/internal/config"
	"github.com/VTWoods/GrimmoryKoboSync/internal/grimmory"
	"github.com/VTWoods/GrimmoryKoboSync/internal/nickel"
	"github.com/VTWoods/GrimmoryKoboSync/internal/wifi"
)

// WifiKeeper abstracts the Wi-Fi lifecycle manager so Engine can be unit-tested.
type WifiKeeper interface {
	Acquire(ctx context.Context, netConnected <-chan struct{}) error
	Release()
}

// Summary describes the outcome of a single sync run.
type Summary struct {
	Downloaded int
	Removed    int
	Skipped    int
	Cancelled  bool
	Rescanned  bool
}

// Engine coordinates Wi-Fi keepalive, Grimmory catalog sync, NickelDBus progress UI,
// and post-sync library rescanning.
type Engine struct {
	cfg      config.Config
	grimmory grimmory.API
	nickel   nickel.Client
	wifi     WifiKeeper
	logger   *slog.Logger
}

// NewEngine wires together a sync Engine.
func NewEngine(cfg config.Config, api grimmory.API, nc nickel.Client, wk WifiKeeper, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	return &Engine{
		cfg:      cfg,
		grimmory: api,
		nickel:   nc,
		wifi:     wk,
		logger:   logger,
	}
}

// Run executes a full synchronization cycle with native progress feedback.
func (e *Engine) Run(parentCtx context.Context) (Summary, error) {
	var summary Summary

	sigCtx, stopSignals := context.WithCancel(parentCtx)
	defer stopSignals()

	signals, err := e.nickel.SubscribeSignals(sigCtx)
	if err != nil {
		e.logger.Warn("failed to subscribe to NickelDBus signals; cancel button disabled", "error", err)
	}

	syncCtx, cancelSync := context.WithCancel(parentCtx)
	defer cancelSync()

	netConnected := make(chan struct{}, 4)
	doneProcessing := make(chan struct{}, 2)

	if signals != nil {
		go func() {
			for ev := range signals {
				switch ev.Type {
				case nickel.SignalNetworkConnected:
					select {
					case netConnected <- struct{}{}:
					default:
					}
				case nickel.SignalDialogResult:
					// Result 0 corresponds to the Reject ("Cancel") button.
					if ev.Result == 0 {
						e.logger.Info("sync cancelled by user via dialog")
						cancelSync()
					}
				case nickel.SignalDoneProcessing:
					select {
					case doneProcessing <- struct{}{}:
					default:
					}
				}
			}
		}()
	}

	dialogOpen := false
	if err := e.nickel.OpenProgressDialog("Grimmory Sync", "Enabling Wi-Fi and connecting...", "Cancel"); err != nil {
		e.logger.Warn("failed to open NickelDBus progress dialog", "error", err)
	} else {
		dialogOpen = true
	}

	closeDialog := func() {
		if dialogOpen {
			_ = e.nickel.CloseProgressDialog()
			dialogOpen = false
		}
	}
	defer closeDialog()

	// Step 1: Ensure Wi-Fi is connected and stays awake for the entire sync.
	if err := e.wifi.Acquire(syncCtx, netConnected); err != nil {
		return e.handleRunError(summary, syncCtx, closeDialog, fmt.Errorf("Wi-Fi setup failed: %w", err))
	}
	defer e.wifi.Release()

	// Step 2: Load local state & fetch Grimmory catalog.
	state, err := LoadState(e.cfg.Sync.StateFile)
	if err != nil {
		e.logger.Warn("could not load previous sync state; starting fresh", "error", err)
		state = State{Books: make(map[string]LocalBook)}
	}

	e.updateIndeterminate("Fetching book list from Grimmory...")
	catalog, err := e.grimmory.FetchCatalog(syncCtx, state.SyncToken)
	if err != nil {
		return e.handleRunError(summary, syncCtx, closeDialog, fmt.Errorf("fetch catalog: %w", err))
	}

	toDownload, toRemove := e.planChanges(catalog, state)
	summary.Skipped = len(catalog.Books) - len(toDownload)
	if summary.Skipped < 0 {
		summary.Skipped = 0
	}

	e.logger.Info("sync plan computed",
		"remote_books", len(catalog.Books),
		"to_download", len(toDownload),
		"to_remove", len(toRemove),
	)

	// Step 3: Download new/updated books with throttled progress updates.
	totalBooks := len(toDownload)
	throttle := e.cfg.Nickel.ProgressThrottle()

	for i, book := range toDownload {
		if err := syncCtx.Err(); err != nil {
			summary.Cancelled = true
			break
		}

		displayTitle := book.Title
		if displayTitle == "" {
			displayTitle = book.ID
		}
		header := fmt.Sprintf("Downloading (%d/%d):\n%s", i+1, totalBooks, displayTitle)
		_ = e.nickel.UpdateProgress(header, 0, totalBooks*100, i*100, "%p%")

		dest := BookDestination(e.cfg.Sync.DownloadDir, e.cfg.Sync.SubdirByAuthor, book)
		var lastUpdate time.Time
		written, err := e.downloadAtomic(syncCtx, book, dest, func(cur, total int64) {
			if total <= 0 {
				return
			}
			if throttle > 0 && time.Since(lastUpdate) < throttle {
				return
			}
			lastUpdate = time.Now()
			bookPct := int((cur * 100) / total)
			if bookPct > 100 {
				bookPct = 100
			}
			_ = e.nickel.UpdateProgress(header, 0, totalBooks*100, i*100+bookPct, "%p%")
		})
		if err != nil {
			if errors.Is(err, context.Canceled) {
				summary.Cancelled = true
				break
			}
			return e.handleRunError(summary, syncCtx, closeDialog, fmt.Errorf("download %q: %w", displayTitle, err))
		}

		// If the book's path changed (e.g. renamed title/author), clean up the old copy.
		if prev, exists := state.Books[book.ID]; exists && prev.LocalPath != "" && prev.LocalPath != dest {
			_ = os.Remove(prev.LocalPath)
		}

		state.Books[book.ID] = LocalBook{
			ID:        book.ID,
			Title:     book.Title,
			Author:    book.Author,
			Version:   book.Version,
			LocalPath: dest,
			Size:      written,
			SyncedAt:  time.Now().UTC(),
		}
		summary.Downloaded++
		_ = SaveState(e.cfg.Sync.StateFile, state)
	}

	// Step 4: Remove local books no longer on Grimmory (only if delete_removed=true and not cancelled).
	if !summary.Cancelled && len(toRemove) > 0 {
		e.updateIndeterminate(fmt.Sprintf("Removing %d deleted book(s)...", len(toRemove)))
		for _, id := range toRemove {
			local, exists := state.Books[id]
			if !exists {
				continue
			}
			if local.LocalPath != "" {
				if err := os.Remove(local.LocalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					e.logger.Warn("failed to remove local book", "path", local.LocalPath, "error", err)
				}
			}
			delete(state.Books, id)
			summary.Removed++
		}
	}

	if !summary.Cancelled {
		if catalog.NextSyncToken != "" {
			state.SyncToken = catalog.NextSyncToken
		}
		state.LastSync = time.Now().UTC()
		if err := SaveState(e.cfg.Sync.StateFile, state); err != nil {
			e.logger.Warn("failed to save final state", "error", err)
		}
	}

	// Step 5: Release Wi-Fi keepalive before handing off to local Nickel rescan.
	e.wifi.Release()
	closeDialog()

	// Step 6: Trigger library refresh on Nickel if any books changed.
	if summary.Cancelled {
		msg := fmt.Sprintf("Cancelled after %d book(s).", summary.Downloaded)
		_ = e.nickel.Toast(e.cfg.Nickel.ToastDurationMs, "Grimmory Sync Cancelled", msg)
		if summary.Downloaded > 0 {
			e.triggerRescan(parentCtx, doneProcessing, &summary)
		}
		return summary, context.Canceled
	}

	if summary.Downloaded > 0 || summary.Removed > 0 {
		msg := fmt.Sprintf("Downloaded %d, removed %d. Refreshing library...", summary.Downloaded, summary.Removed)
		_ = e.nickel.Toast(e.cfg.Nickel.ToastDurationMs, "Grimmory Sync Complete", msg)
		e.triggerRescan(parentCtx, doneProcessing, &summary)
	} else {
		_ = e.nickel.Toast(e.cfg.Nickel.ToastDurationMs, "Grimmory Sync", "Library is already up to date.")
	}

	return summary, nil
}

func (e *Engine) planChanges(catalog grimmory.CatalogResult, state State) (toDownload []grimmory.RemoteBook, toRemove []string) {
	seen := make(map[string]struct{}, len(catalog.Books))
	for _, book := range catalog.Books {
		seen[book.ID] = struct{}{}
		if book.Removed {
			if e.cfg.Sync.DeleteRemoved {
				if _, exists := state.Books[book.ID]; exists {
					toRemove = append(toRemove, book.ID)
				}
			}
			continue
		}

		local, exists := state.Books[book.ID]
		if !exists || !fileExists(local.LocalPath) || (book.Version != "" && local.Version != book.Version) {
			toDownload = append(toDownload, book)
		}
	}

	if e.cfg.Sync.DeleteRemoved && catalog.IsFullSnapshot {
		for id := range state.Books {
			if _, ok := seen[id]; !ok {
				toRemove = append(toRemove, id)
			}
		}
	}
	return toDownload, toRemove
}

func (e *Engine) downloadAtomic(ctx context.Context, book grimmory.RemoteBook, dest string, onProgress grimmory.ProgressFunc) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return 0, fmt.Errorf("create download directory: %w", err)
	}

	partPath := dest + ".part"
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, fmt.Errorf("create temp file: %w", err)
	}

	written, err := e.grimmory.Download(ctx, book, f, onProgress)
	closeErr := f.Close()
	if err != nil {
		_ = os.Remove(partPath)
		return 0, err
	}
	if closeErr != nil {
		_ = os.Remove(partPath)
		return 0, closeErr
	}

	if err := os.Rename(partPath, dest); err != nil {
		_ = os.Remove(partPath)
		return 0, fmt.Errorf("move downloaded book into place: %w", err)
	}
	return written, nil
}

func (e *Engine) triggerRescan(ctx context.Context, doneCh <-chan struct{}, summary *Summary) {
	e.logger.Info("triggering Nickel library rescan", "full", e.cfg.Nickel.FullRescan)
	if err := e.nickel.RescanBooks(e.cfg.Nickel.FullRescan); err != nil {
		e.logger.Error("pfmRescanBooks failed", "error", err)
		return
	}
	summary.Rescanned = true

	if e.cfg.Nickel.WaitForRescan {
		select {
		case <-doneCh:
			e.logger.Info("Nickel finished processing imported books")
		case <-time.After(60 * time.Second):
			e.logger.Warn("timed out waiting for pfmDoneProcessing signal")
		case <-ctx.Done():
		}
	}
}

func (e *Engine) updateIndeterminate(body string) {
	_ = e.nickel.UpdateProgress(body, -1, -1, -1, "")
}

func (e *Engine) handleRunError(summary Summary, syncCtx context.Context, closeDialog func(), err error) (Summary, error) {
	closeDialog()
	if errors.Is(err, context.Canceled) || syncCtx.Err() != nil {
		summary.Cancelled = true
		_ = e.nickel.Toast(e.cfg.Nickel.ToastDurationMs, "Grimmory Sync", "Sync cancelled.")
		return summary, context.Canceled
	}
	if errors.Is(err, wifi.ErrAirplaneMode) {
		e.logger.Warn("sync aborted: airplane mode is enabled")
		_ = e.nickel.ShowAlert("Airplane Mode Enabled", "Please disable Airplane Mode before syncing with Grimmory.", "OK")
		return summary, err
	}
	e.logger.Error("sync failed", "error", err)
	_ = e.nickel.ShowAlert("Grimmory Sync Failed", err.Error(), "OK")
	return summary, err
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
