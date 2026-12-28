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
`/Applications`. Because Homebrew downloads through `curl`, the app is not
browser-quarantined, so it opens normally without `xattr` or Gatekeeper prompts.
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

> **Note:** releases are currently ad-hoc signed rather than notarized with an
> Apple Developer ID. Browser-downloaded DMGs are quarantined by macOS and may
> be blocked by Gatekeeper. The Homebrew path above avoids this; notarization
> can be enabled in the release workflow once Developer ID secrets are added.

### Build from source

Requirements: macOS 13+, Swift toolchain, Go 1.26+, and an ffmpeg binary with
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

Install the addon in Stremio via the app's **Open Installer Page** button, or
add `http://127.0.0.1:7077/manifest.json` manually (Stremio → Addons → Install
from URL).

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
- Optional Developer ID signing/notarization secrets:
  `MACOS_CERT_P12`, `MACOS_CERT_PASSWORD`, `KEYCHAIN_PASSWORD`, `APPLE_ID`,
  `APPLE_APP_PASSWORD`, `APPLE_TEAM_ID`. When present, the workflow signs all
  nested binaries and the Sparkle framework, notarizes, and staples both the app
  and DMG.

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
- `scripts/notarize-macos-app.sh` — optional notarization/stapling.
- `deploy/` — manual LaunchAgent template and installer.
- `.github/workflows/release.yml` — tag-triggered release pipeline.
- `test/smoke.py` — live end-to-end smoke test.

## Known limitations

- Releases are currently ad-hoc signed; direct browser DMG downloads can be
  blocked by Gatekeeper until Developer ID notarization secrets are configured.
- Search returns the first results page (the site does not expose further
  search pages through the app's flow).
- All video/audio traffic is proxied through the local daemon because CDN URLs
  are bound to the app User-Agent.
- The first play of an uncached episode needs a few seconds to produce initial
  segments; a full ~1h episode takes a few minutes to transcode. Deep seeking
  works fully once the episode is generated.
- The release workflow currently targets Apple Silicon (`arm64`).
