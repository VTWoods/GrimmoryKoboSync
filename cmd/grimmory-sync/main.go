package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	_ "golang.org/x/crypto/x509roots/fallback"

	"github.com/VTWoods/GrimmoryKoboSync/internal/config"
	"github.com/VTWoods/GrimmoryKoboSync/internal/grimmory"
	"github.com/VTWoods/GrimmoryKoboSync/internal/nickel"
	syncpkg "github.com/VTWoods/GrimmoryKoboSync/internal/sync"
	"github.com/VTWoods/GrimmoryKoboSync/internal/wifi"
)

var (
	version         = "dev"
	newNickelClient = func() (nickel.Client, error) {
		return nickel.NewDBusClient()
	}
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("grimmory-sync", flag.ContinueOnError)
	configPath := fs.String("config", config.DefaultConfigPath, "Path to config.yaml")
	dryRun := fs.Bool("dry-run", false, "Use a dry-run NickelDBus mock (for desktop testing)")
	showVersion := fs.Bool("version", false, "Print version and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *showVersion {
		fmt.Printf("grimmory-sync %s\n", version)
		return 0
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "grimmory-sync: %v\n", err)
		if !*dryRun {
			if nc, nErr := newNickelClient(); nErr == nil {
				_ = nc.ShowAlert("Grimmory Sync Config Error", err.Error(), "OK")
				_ = nc.Close()
			}
		}
		return 1
	}

	logger, closeLog := setupLogger(cfg.Sync.LogFile)
	defer closeLog()

	logger.Info("starting grimmory-sync", "version", version, "mode", cfg.Grimmory.Mode, "dry_run", *dryRun)

	// Connect to NickelDBus (or dry-run logger).
	var nc nickel.Client
	if *dryRun {
		nc = &nickel.DryRunClient{Logger: logger}
	} else {
		dbusClient, err := newNickelClient()
		if err != nil {
			logger.Error("unable to connect to NickelDBus", "error", err)
			return 1
		}
		nc = dbusClient
	}
	defer nc.Close()

	// Prevent overlapping syncs if user taps NickelMenu twice.
	unlock, locked, err := acquireLock(cfg.Sync.LockFile)
	if err != nil {
		logger.Error("lockfile error", "error", err)
		return 1
	}
	if !locked {
		logger.Info("another grimmory-sync instance is already running")
		_ = nc.Toast(cfg.Nickel.ToastDurationMs, "Grimmory Sync", "A sync is already in progress.")
		return 0
	}
	defer unlock()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	apiClient := grimmory.NewClient(cfg.Grimmory, cfg.Sync.PreferKepub)
	wifiMgr := wifi.NewManager(cfg.Wifi, cfg.Grimmory.BaseURL, nc, logger)
	engine := syncpkg.NewEngine(cfg, apiClient, nc, wifiMgr, logger)

	summary, err := engine.Run(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			logger.Info("sync cancelled", "downloaded", summary.Downloaded)
			return 0
		}
		logger.Error("sync failed", "error", err)
		return 1
	}

	logger.Info("sync completed",
		"downloaded", summary.Downloaded,
		"removed", summary.Removed,
		"skipped", summary.Skipped,
		"rescanned", summary.Rescanned,
	)
	return 0
}

func setupLogger(logPath string) (*slog.Logger, func()) {
	var writers []io.Writer
	writers = append(writers, os.Stderr)
	var file *os.File

	if logPath != "" {
		if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err == nil {
			// Truncate log if it exceeds 512 KiB so it never fills Kobo storage.
			if info, err := os.Stat(logPath); err == nil && info.Size() > 512*1024 {
				_ = os.Remove(logPath)
			}
			if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
				file = f
				writers = append(writers, f)
			}
		}
	}

	handler := slog.NewTextHandler(io.MultiWriter(writers...), &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})
	return slog.New(handler), func() {
		if file != nil {
			_ = file.Close()
		}
	}
}

func acquireLock(path string) (unlock func(), acquired bool, err error) {
	if path == "" {
		return func() {}, true, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		_ = os.Remove(path)
	}, true, nil
}
