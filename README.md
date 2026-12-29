# Zetflix for Stremio

A native macOS menu-bar app and local Stremio addon for **Zetflix** (`zetflix.run`
and rotating mirrors). It resolves Zetflix catalog items and normal Stremio
Cinemeta (`tt…`) items into high-quality streams, remuxes DASH to seekable
multi-audio MPEG-TS HLS with hardware VideoToolbox encoding, and updates itself
through Sparkle and GitHub Releases.

## Installation

### Homebrew (recommended)

```bash
brew install --cask pomo-mondreganto/zetflix/zetflix
```

Homebrew automatically taps `pomo-mondreganto/zetflix` and installs the app into
`/Applications`. The cask clears macOS's download quarantine automatically, so
the app opens normally without any `xattr` command or Gatekeeper prompt.
Sparkle handles all future updates (`auto_updates true`).

Equivalent two-step form:

```bash
brew tap pomo-mondreganto/zetflix
brew install --cask zetflix
```

After installation, open **Zetflix** from Applications, then click the menu-bar
icon → **Install Service**.

Uninstall:

```bash
brew uninstall --cask zetflix
brew uninstall --zap --cask zetflix   # also remove preferences/LaunchAgent/logs
```

### Direct DMG

Download the latest DMG from
[GitHub Releases](https://github.com/pomo-mondreganto/zetflix-stremio/releases/latest),
drag **Zetflix** onto the **Applications** shortcut, and open it.

> **Note:** macOS may block a browser-downloaded app that has been quarantined.
> The Homebrew path above is recommended for a clean one-command install.

### Build from source

Requirements: macOS 26+, Swift 6.3 toolchain, Go 1.27+, and an ffmpeg binary with
`h264_videotoolbox`, `hevc_videotoolbox`, and `aac_at` (Stremio's bundled ffmpeg
is detected automatically).

```bash
./scripts/build-macos-app.sh
open dist/Zetflix.app
```

`scripts/build-macos-app.sh` cross-compiles the Go daemon, builds the SwiftUI
app, bundles ffmpeg and Sparkle, signs, and produces `dist/Zetflix-<version>.zip`
and a drag-install `dist/Zetflix-<version>.dmg`.

## Using the app

The menu-bar icon shows whether the daemon is running. The menu and settings
window provide:

- **Service** — start, stop, restart, install/uninstall the per-user LaunchAgent,
  and automatically restart it after crashes or login.
- **Stremio** — open the local installer page or copy the addon manifest URL.
- **Network** — port (default `7077`; macOS AirPlay owns `7000`) and
  localhost-only vs LAN bind.
- **Streaming quality** — **HEVC/H.265** by default (about half the bandwidth and
  disk usage of H.264), or H.264 for compatibility, plus bitrate selection.
- **Cache** — view transcode cache size and clear it.
- **Logs** — tail `~/Library/Logs/zetflix-stremio.log`.
- **Updates** — Sparkle update checks from GitHub Releases.

Install the addon in Stremio: use the app's **Copy Addon URL** button (or the
installer page's copy button), then open Stremio → Addons → Add addon →
**Install from URL** and paste:

```
http://127.0.0.1:7077/manifest.json
```

Include the `http://` scheme — Stremio will otherwise try HTTPS.

Default audio prefers a track labelled `Original`/`Оригинал`, then English, then
the first track. Stremio's native player exposes the audio picker.

## Features

- **Catalog** — Zetflix movies (`/filmy/`) and series (`/serialis/`), with paging
  through Stremio's `skip` extra.
- **Search** — movie and series search catalogs.
- **Metadata** — posters, descriptions, years, genres, and full episode lists.
- **Cinemeta integration** — streams are also resolved for normal Stremio
  `tt…` items by matching title/year on Zetflix (including season/episode
  mapping).
- **High-quality DASH pipeline** — fetches the DASH manifest with the app
  User-Agent, parallel-prefetches source segments, rewrites the MPD through a
  local proxy, and runs hardware-transcoded ffmpeg sessions.
- **Multi-audio HLS** — one stream entry with all source audio tracks exposed as
  native Stremio audio renditions; MPEG-TS segments seek/resume correctly in
  libmpv.
- **Fallback HLS proxy** — rewrites playlists, preserves Range/206, maps
  `.interkh.com` hosts to `.showvid.ws`, and supplies the required User-Agent.
- **Session management** — idle timeout, TTL cleanup, max-session pruning, and
  shutdown cancellation.
- **Chunked parallel transcoding + fast seek** — sessions are split into 20s
  chunks (5 segments) processed by `ZF_CHUNK_WORKERS` ffmpeg workers (VideoToolbox
  concurrency capped at 2 with retry/backoff validation). A full synthetic VOD
  playlist gives Stremio the correct duration immediately. Chunks carry global
  PTS offsets so seeking and playback across chunk boundaries are seamless.
  Seeking to an ungenerated position prefetches that chunk's source, starts a
  priority worker, and waits only for the requested chunk instead of all
  preceding footage. Only the default audio track is generated with video; other
  audio tracks are transcoded lazily when selected.

## Architecture

```text
Stremio (libmpv)
      │  HTTP 127.0.0.1:7077
      ▼
Go daemon (single ~7 MB binary, no Node runtime)
  ├─ scraper/catalog/meta/stream endpoints (goquery + embed JS parser)
  ├─ /hls proxy and /dash-hls master/playlist/segment serving
  ├─ /dashbase source proxy with parallel prefetch
  ├─ ffmpeg session manager (VideoToolbox + AudioToolbox)
  └─ context-bound HTTP + exec.CommandContext everywhere
      │
      ▼
SwiftUI menu-bar app (Sparkle, LaunchAgent control)
      │
      ▼
Sparkle → GitHub Releases appcast.xml
```

The app and daemon are separate processes:

- `Zetflix.app` provides the menu-bar UI and writes
  `~/Library/LaunchAgents/org.zetflix.stremio.plist`.
- Launchd runs the bundled Go daemon in the per-user **Background** session
  (`user/<uid>`), which avoids Aqua on-demand throttling and keeps the service
  alive independently of the GUI.
- The daemon bundles a static Jellyfin ffmpeg build (GPL, with VideoToolbox and
  AudioToolbox). Playback speed is dominated by hardware ffmpeg encoding;
  the Go process itself is idle at roughly 15–25 MB RSS.

### Why HTML parsing?

The Zetflix Android app itself uses HTML parsing: `SiteCatalogApi` parses the
DLE catalog/detail pages with Jsoup and `SiteVideoApi` extracts the embedded
`seasons:`/`source:` JavaScript object from the player page. There is no
separate catalog JSON API.

## Configuration

Environment variables:

| Variable | Default | Purpose |
| --- | --- | --- |
| `PORT` | `7077` | HTTP port |
| `HOST` | `0.0.0.0` (app: `127.0.0.1`) | Bind address |
| `ZETFLIX_BASE` | `https://zetflix.run/` | Preferred mirror |
| `ZETFLIX_TZ` | `Europe/Moscow` | Timezone for dated mirror domains |
| `ZF_FFMPEG` | auto-detected | ffmpeg binary path |
| `ZF_VIDEO_CODEC` | `h264` (app: `hevc`) | `h264` or `hevc` |
| `ZF_VIDEO_BITRATE` | `8M` / `4M` (HEVC) | Target video bitrate |
| `ZF_VIDEO_MAXRATE` | `10M` / `6M` (HEVC) | Encoder max rate |
| `ZF_VIDEO_BUFSIZE` | `16M` / `8M` (HEVC) | Encoder buffer size |
| `ZF_AUDIO_INDEX` | auto | Force default audio track index |
| `ZF_CACHE_ROOT` | `<tmp>/zetflix-stremio-hls` | HLS session cache |
| `ZF_MAX_SESSIONS` | `4` | Maximum cached transcoded sessions |
| `ZF_IDLE_TIMEOUT_MS` | `300000` | Kill idle active sessions |
| `ZF_SESSION_TTL_MS` | `86400000` | Completed-session cache TTL |
| `ZF_CLEANUP_INTERVAL_MS` | `30000` | Cleanup loop interval |
| `ZF_PREFETCH_CONCURRENCY` | `16` | Parallel DASH source prefetch workers |
| `ZF_CHUNK_WORKERS` | `2` | Parallel chunk transcode workers (VideoToolbox encodes capped at 2; seek requests prioritized) |

## Development

```bash
# Go unit tests
cd daemon
go test ./...
go vet ./...

# Live end-to-end smoke test (Python stdlib, no Node)
go build -o zetflix-daemon .
python3 ../test/smoke.py ./zetflix-daemon

# Run the daemon directly
PORT=7077 HOST=127.0.0.1 ZF_FFMPEG=/Applications/Stremio.app/Contents/MacOS/ffmpeg ./zetflix-daemon
```

See `daemon/` for the Go source and `app/Sources/ZetflixMenuBar/` for the
SwiftUI app.

## Releases and Homebrew

- Push a tag `v1.1.0` to run `.github/workflows/release.yml`.
- The workflow tests the Go daemon, builds an arm64 app with bundled Node-free
  Go daemon and Jellyfin ffmpeg, generates a signed Sparkle `appcast.xml`, and
  publishes:
  - `Zetflix-1.1.0.zip` (Sparkle archive)
  - `Zetflix-1.1.0.dmg` (drag-install DMG with Applications shortcut)
  - `appcast.xml`
- Sparkle public key: `kd4V9ZDI3buC7n7aTn9uk0fJvhqjrakzZEy9AyduM8g=`.
  The private key is kept locally in `.sparkle/ed_key` (gitignored) and must be
  set as the GitHub secret `SPARKLE_PRIVATE_KEY`; the appcast is signed with it.
Homebrew cask maintenance (after a release asset exists):

```bash
# Generate the cask with the real DMG SHA-256
./scripts/make-cask.sh 1.1.0 dist/Zetflix-1.1.0.dmg > ../homebrew-zetflix/Casks/zetflix.rb

# In the tap repository
git add Casks/zetflix.rb && git commit -m "Update zetflix to 1.1.0" && git push
```

The tap lives at `pomo-mondreganto/homebrew-zetflix`; the cask marks
`auto_updates true` so Sparkle updates are not overwritten by Homebrew.

## Files

- `daemon/` — Go daemon (scraper, parser, HTTP routes, HLS/DASH proxy, ffmpeg
  sessions, tests).
- `app/` — SwiftUI menu-bar app (SwiftPM + embedded Sparkle).
- `scripts/build-macos-app.sh` — builds and packages app/DMG/zip.
- `scripts/make-dmg.sh` — creates the drag-install DMG.
- `scripts/make-cask.sh` — generates the Homebrew cask with the DMG checksum.
- `deploy/` — manual LaunchAgent template and installer.
- `.github/workflows/release.yml` — tag-triggered release pipeline.
- `test/smoke.py` — live end-to-end smoke test.

## Known limitations

- Direct browser DMG downloads can be blocked by Gatekeeper; use the Homebrew
  cask for a clean install.
- Search returns the first results page (the site does not expose further
  search pages through the app's flow).
- All video/audio traffic is proxied through the local daemon because CDN URLs
  are bound to the app User-Agent.
- The first play of an uncached episode needs a few seconds to produce initial
  segments; a full ~1h episode takes a few minutes to transcode. Deep seeking
  works fully once the episode is generated.
- The release workflow currently targets Apple Silicon (`arm64`).
