# GrimmoryKoboSync

A lightweight, zero-dependency Kobo e-reader synchronization client for **Grimmory** (the self-hosted digital library manager). Launched directly from **NickelMenu**, it uses **NickelDBus** over D-Bus to:

1. **Keep Wi-Fi awake** for the entire transfer (`nsForceWifi("enable")`, `wfmConnectWirelessSilently`, plus a background watchdog and automatic cleanup/restore).
2. **Synchronize books from Grimmory** into `/mnt/onboard/Grimmory/` with FAT32-safe filenames, atomic `.part` writes, and incremental manifest tracking (`state.json`).
3. **Display native Kobo progress dialogs** with a live progress bar and a working **Cancel** button (`dlgConfirm*` + `dlgConfirmResult`).
4. **Refresh your Kobo library** automatically when books are added, updated, or removed (`pfmRescanBooks` / `pfmRescanBooksFull`).

---

## Prerequisites

Install both mods on your Kobo before installing `GrimmoryKoboSync`:

- [NickelMenu](https://pgaskin.net/NickelMenu/)
- [NickelDBus](https://github.com/shermp/NickelDBus) (v0.2.0 or newer for flexible progress dialogs)

---

## Installation

1. Download the latest `GrimmoryKoboSync-vX.Y.Z-kobo.zip` from **Releases** (or build it yourself with `make package`).
2. Connect your Kobo to your computer via USB and extract the zip directly onto the root of the Kobo drive (`/mnt/onboard`). This creates:
   - `.adds/grimmory-sync/grimmory-sync`
   - `.adds/grimmory-sync/config.example.toml`
   - `.adds/nm/grimmory`
3. Copy `.adds/grimmory-sync/config.example.toml` to `.adds/grimmory-sync/config.toml` and edit it with your Grimmory URL and token/credentials.
4. Safely eject your Kobo. A **Sync Grimmory** entry will appear in your NickelMenu (`main` and `library` menus).

---

## Configuration

`GrimmoryKoboSync` supports two Grimmory synchronization modes in `.adds/grimmory-sync/config.toml`:

### Mode 1: Kobo Sync Token (Recommended)
Uses Grimmory's built-in Kobo sync endpoint (`/api/kobo/<token>/v1/library/sync`), automatically honoring your configured Grimmory Kobo shelf and server-side `kepubify` (`.kepub.epub`) conversion:

```toml
[grimmory]
base_url = "https://books.example.com"
mode = "kobo"
kobo_token = "YOUR_GRIMMORY_KOBO_SYNC_TOKEN"
```

### Mode 2: Grimmory REST API
Uses `/api/v1/auth/login` (or `api_token`) and `/api/v1/books`, with optional shelf filtering:

```toml
[grimmory]
base_url = "https://books.example.com"
mode = "rest"
username = "your-username"
password = "your-password"
shelves = ["Kobo"]
```

See [packaging/config.example.toml](packaging/config.example.toml) for all options (`delete_removed`, `restore_wifi_off`, `full_rescan`, `prefer_kepub`, etc.).

---

## Building from Source

```bash
# Run unit tests
make test

# Cross-compile static ARMv7 binary for Kobo
make build-kobo

# Build ready-to-extract Kobo zip archive
make package
```

### Local Dry-Run Testing
You can test your `config.toml` against a live Grimmory server on your workstation without a Kobo by passing `-dry-run`:

```bash
make build
./bin/grimmory-sync -config ./config.toml -dry-run
```

---

## Troubleshooting

- Logs are written to `/mnt/onboard/.adds/grimmory-sync/sync.log` (automatically capped at 512 KiB).
- If you see `NickelDBus not available`, verify NickelDBus is installed and reboot your Kobo.
- HTTPS connections embed Mozilla's root CA bundle (`x509roots/fallback`), so modern Let's Encrypt / reverse-proxy certificates work even on older Kobo firmware.
