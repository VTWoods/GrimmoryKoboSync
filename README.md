# GrimmoryKoboSync

A lightweight, zero-dependency Kobo e-reader synchronization client for **Grimmory** over **OPDS 1.2**. Launched directly from **NickelMenu**, it uses **NickelDBus** over D-Bus to:

1. **Keep Wi-Fi awake** for the entire transfer (`nsForceWifi("enable")`, `wfmConnectWirelessSilently`, plus a background watchdog and automatic cleanup/restore).
2. **Synchronize books from Grimmory's OPDS feed** into `/mnt/onboard/Grimmory/` with HTTP Basic Auth, automatic pagination (`rel="next"`), optional shelf filtering, FAT32-safe filenames, atomic `.part` writes, and local manifest tracking (`state.json`).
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
3. Copy `.adds/grimmory-sync/config.example.toml` to `.adds/grimmory-sync/config.toml` and edit it with your Grimmory OPDS URL and credentials.
4. Safely eject your Kobo. A **Sync Grimmory** entry will appear in your NickelMenu (`main` and `library` menus).

---

## Configuration

Edit `.adds/grimmory-sync/config.toml` with your Grimmory OPDS feed URL and credentials (make sure your Grimmory user has OPDS access enabled):

```toml
[grimmory]
opds_url = "https://books.example.com/api/v1/opds"
username = "your-opds-username"
password = "your-opds-password"

# Optional: sync only specific shelf/library titles from the OPDS navigation tree.
# Leave empty to sync All Books (or point opds_url directly to a shelf feed URL).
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
You can test your `config.toml` against a live Grimmory OPDS feed on your workstation without a Kobo by passing `-dry-run`:

```bash
make build
./bin/grimmory-sync -config ./config.toml -dry-run
```

---

## Troubleshooting

- Logs are written to `/mnt/onboard/.adds/grimmory-sync/sync.log` (automatically capped at 512 KiB).
- If you see `NickelDBus not available`, verify NickelDBus is installed and reboot your Kobo.
- HTTPS connections embed Mozilla's root CA bundle (`x509roots/fallback`), so modern Let's Encrypt / reverse-proxy certificates work even on older Kobo firmware.
