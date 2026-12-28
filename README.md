# Zetflix → Stremio addon

A Stremio addon that reads the Zetflix catalog (`zetflix.run`), resolves the
player embed into direct HLS streams, and serves them to Stremio.

## macOS app (recommended)

The project ships a native SwiftUI menu-bar app that bundles the Go daemon,
a full-featured static ffmpeg (Jellyfin build with VideoToolbox/AudioToolbox)
and Sparkle auto-updates. No Node or Rust runtime is required.

```bash
./scripts/build-macos-app.sh   # -> dist/Zetflix.app, .zip, .dmg
open dist/Zetflix.app
```

The app adds a menu-bar icon and a settings window:

- **Service**: start / stop / restart, install or remove the per-user
  LaunchAgent (`Background` session, same as the manual setup below).
- **Stremio**: open the installer page or copy
  `http://127.0.0.1:<port>/manifest.json`.
- **Network**: port and localhost-only vs LAN bind.
- **Streaming quality**: **HEVC/H.265** by default (hardware VideoToolbox;
  about half the bandwidth/disk at comparable quality), or H.264 for maximum
  compatibility, plus bitrate.
- **Cache**: current cache size and one-click clear.
- **Logs**: tail of `~/Library/Logs/zetflix-stremio.log`.
- **Updates**: Sparkle update check driven by GitHub Releases.

When the service is installed from the app, the LaunchAgent points at the
bundled `Contents/Resources/daemon/{zetflix-daemon,ffmpeg}` inside the app.
Keep the app in a stable location (e.g. `/Applications/Zetflix.app`); if you
move it, open Settings and press **Save & Restart**.

The daemon is a single Go binary (~10 MB) that scrapes the site with
`goquery`, proxies HLS, and orchestrates DASH prefetch + ffmpeg. It replaces
the old ~115 MB bundled Node runtime. Every outbound HTTP request and ffmpeg
invocation receives a context derived from the request, DASH session, or app
shutdown context; no detached `http.Get` or `exec.Command` calls exist.
Go was chosen over Rust because the workload is I/O/orchestration and the
stdlib + goroutines keep the implementation simpler; the binary and memory
savings versus Rust are small compared with dropping Node, and playback speed
is dominated by hardware ffmpeg encoding.

### Releases and Sparkle (GitHub Releases only)

The workflow in `.github/workflows/release.yml` publishes everything as
GitHub Release assets, so no separate update server is needed:

- tag `v1.2.3` and push → builds an arm64 app with the Go daemon + Jellyfin
  ffmpeg, signs/notarizes when credentials are provided, generates a signed
  `appcast.xml`, and uploads `Zetflix-1.2.3.zip`, `Zetflix-1.2.3.dmg` and
  `appcast.xml` to the release.
- The app's `SUFeedURL` is
  `https://github.com/<owner>/<repo>/releases/latest/download/appcast.xml`
  (set via `GITHUB_REPOSITORY` during the build).
- Sparkle's public key is already wired into the build
  (`kd4V9ZDI3buC7n7aTn9uk0fJvhqjrakzZEy9AyduM8g=`). The matching private key
  was generated locally in `.sparkle/ed_key` (gitignored). Add its contents as
  the repository secret **`SPARKLE_PRIVATE_KEY`** on GitHub; keep it secret.
- Optional signing/notarization secrets: `MACOS_CERT_P12` (base64 `.p12`),
  `MACOS_CERT_PASSWORD`, `KEYCHAIN_PASSWORD`, `APPLE_ID`,
  `APPLE_APP_PASSWORD`, `APPLE_TEAM_ID`. Without them the workflow produces
  an ad-hoc-signed app (works locally; users may need to right-click → Open
  or clear quarantine).
- Build locally with your repo slug so Sparkle points at the right feed:
  `GITHUB_REPOSITORY=owner/repo ./scripts/build-macos-app.sh`.

The workflow currently targets **Apple Silicon (arm64)** and uses Go stable +
Swift. Local builds need `go` and use the ffmpeg found on the machine
(Stremio's bundled ffmpeg is preferred if `FFMPEG_PATH` is unset).

## Run

```bash
cd daemon
go build -o zetflix-daemon .
./zetflix-daemon
# listening on http://localhost:7077
```

Tests:

```bash
cd daemon && go test ./...
python3 test/smoke.py ./daemon/zetflix-daemon   # live end-to-end smoke test
```

Install in Stremio:

1. Open `http://localhost:7077/` and click **Установить в Stremio**, or
2. Stremio → Addons → **Install from URL** → `http://localhost:7077/manifest.json`

For another device on the LAN use `http://<your-ip>:7077/manifest.json` (the
server listens on `0.0.0.0` by default).

Environment variables:

| Variable       | Default          | Purpose                                 |
| -------------- | ---------------- | --------------------------------------- |
| `PORT`         | `7077`           | HTTP port (7000 is taken by AirPlay on macOS) |
| `HOST`         | `0.0.0.0`        | Bind address                            |
| `ZETFLIX_BASE` | `https://zetflix.run/` | Preferred mirror                  |
| `ZETFLIX_TZ`   | `Europe/Moscow`  | Timezone used for dated mirror names    |
| `ZF_FFMPEG`    | auto             | ffmpeg binary (bundled in the app)      |
| `ZF_CACHE_ROOT` | system temp `/zetflix-stremio-hls` | DASH/HLS session cache |
| `ZF_VIDEO_CODEC` | `h264` (app: `hevc`) | `h264` or `hevc` (VideoToolbox)  |
| `ZF_VIDEO_BITRATE` | `8M` / `4M` (HEVC) | Target video bitrate               |

## Run as a background service (launchd)

```bash
./deploy/install-launchd.sh
```

This installs `~/Library/LaunchAgents/org.zetflix.stremio.plist` and bootstraps
it into the per-user `user/<uid>` domain with
`LimitLoadToSessionType: Background`. That matters on macOS: a normal Aqua
LaunchAgent gets parked in `on-demand-only` mode when the GUI session is idle
(or in headless/automation sessions), so `RunAtLoad`/`KeepAlive` stop
spawning. The Background session is independent of the GUI session.

```bash
# status / restart / logs
launchctl print user/$(id -u)/org.zetflix.stremio
launchctl kickstart -k user/$(id -u)/org.zetflix.stremio
tail -f ~/Library/Logs/zetflix-stremio*.log

# remove
launchctl bootout user/$(id -u)/org.zetflix.stremio
rm ~/Library/LaunchAgents/org.zetflix.stremio.plist
```

`install-launchd.sh` builds `daemon/zetflix-daemon` and installs a plist that
pins that binary and binds `127.0.0.1:7077`. Re-run the script after updating
the daemon, or edit the plist if you want `HOST=0.0.0.0` for LAN access.

## What's implemented

- **Catalog** — `Zetflix — Фильмы` (`/filmy/`) and `Zetflix — Сериалы` (`/serialis/`),
  paginated via the `skip` extra.
- **Search** — catalogs with `search` extra; wraps DLE's
  `POST index.php do=search&subaction=search&story=…`.
- **Meta** — detail page metadata plus the full season/episode list for series.
- **Stream** — resolves the current detail page → player iframe → embed JSON →
  episode `hls` / movie `source.hls`.
- **Normal Stremio items** — the addon also serves streams for Cinemeta
  `tt…` ids. It looks up the title/year via Cinemeta, finds the best Zetflix
  match, maps the requested season/episode, and returns the stream. This makes
  Zetflix streams appear on the normal Stremio catalog pages.
- **High-quality path (`· HQ`)** — the site's HLS ladder is capped at ~530p /
  ~0.7 Mbps, while its DASH manifest carries the 1920×800 (1080p-class)
  VP9/AV1 video at 5–10× the bitrate. The addon remuxes DASH to fMP4 HLS with
  the ffmpeg bundled inside Stremio (`/Applications/Stremio.app/Contents/
  MacOS/ffmpeg`): video is stream-copied losslessly and **all** audio tracks
  are transcoded to AAC via AudioToolbox (`aac_at`) when available, falling
  back to the software `aac` encoder (WebKit MSE supports `vp09`+`mp4a`, not
  Opus-in-MP4). It is returned as a single HQ stream whose HLS master carries
  one `#EXT-X-MEDIA:TYPE=AUDIO` rendition per track, so Stremio's player
  shows its built-in audio track picker. The low-quality source HLS is only
  used as a fallback when ffmpeg/DASH is unavailable.
- **HLS proxy** (`/hls?url=…`) — rewrites playlists and proxies media/audio
  segments. Required, see below.

> After changing the manifest (e.g. `idPrefixes` or resources), Stremio keeps
> the old manifest cached. Re-add the addon URL (or use Update on the addon
> page) so Stremio fetches `/manifest.json` again.

## How the source works (reverse-engineered)

Decompiled from the official Android app `ru.hopekalur.zflix` v1.0.1. The app is
the source of truth for the domain and fetch logic.

### Domain rotation

`SiteDomainResolver` builds mirrors as `https://<d><MMM>.zet-flix.online/`
(lowercase English month, e.g. `26dec`). It tries the saved base,
`https://zetflix.run/`, date offsets `[0, -1, 1, -2, 2, 3]`, then
`zetflix.online`, `zet-flix.online`, `go.zet-flix.online`, and `zetflix-hd.run`.

This addon tries the same candidates (with `zetflix.run` first) and remembers
the first working base per request. Paths are mirror-independent, so a stale
domain just causes a fallback to the next mirror.

### Catalog

The site is DataLife Engine:

- list pages: `/filmy/`, `/serialis/`, pagination `/filmy/page/2/`
- cards: `article.card` with `h2 a`, `a.card__img img`
- kind inference: "сезон/серия/сериал" in text, or `-zs.`, `serial`, `dorama`
  in the URL, otherwise movie
- uploads on `*.zet-flix.online/uploads/...` map to `https://zetimage.net/...`

### Stream resolution

1. Fetch the detail page.
2. Find the `<iframe src>` whose path contains `/embed/` (the app looked for
   `ortified.ws/embed/movie/`; the player host rotates between
   `api.datavex.ws`, `api.ortified.ws`, `api.corevia.ws`, `api.nextembed.ws`, …).
   The player host list lives in the site's `__actualize.js` regex.
3. Fetch the embed with the detail page as `Referer` (we also try known player
   hosts as fallbacks).
4. Parse the JavaScript object in the embed:
   - series: `seasons: [{ season, blocked, episodes: [{ episode, title, hls, … }] }]`
   - movies: `source: { dash: "…", hls: "…" }`
5. Return the `hls` URL.

### Two gotchas handled by the proxy

- **DNAME hosts.** The CDN uses `*.interkh.com` which is a DNAME alias of
  `*.showvid.ws`. Some resolvers (macOS in particular) fail to resolve
  DNAME-only names. The addon rewrites CDN hosts to `*.showvid.ws`.
- **User-Agent-bound signatures.** Media segment URLs are signed against the
  exact User-Agent (`Mozilla/5.0 (Linux; Android 13; Redmi Note 10 Pro) …`).
  A Stremio player sends its own UA and gets `410 Gone`. The addon therefore
  proxies playlists and segments with the app UA, preserving `Range`/`206`.

The proxy intentionally only allows `*.showvid.ws` and `*.interkh.com` so a
publicly hosted instance isn't an open proxy.

## Files

- `daemon/` — Go daemon: mirror resolution, scraping, embed parsing, stream
  resolution, caching, Stremio HTTP routes, HLS proxy, DASH prefetch and ffmpeg
  session management. All requests/commands are context-bound.
- `app/` — SwiftUI menu-bar app (SwiftPM + Sparkle).
- `scripts/build-macos-app.sh` — bundles app, Go binary, ffmpeg, Sparkle; signs
  and packages `.zip`/`.dmg`.
- `scripts/notarize-macos-app.sh` — optional notarization/staple.
- `.github/workflows/release.yml` — tag-triggered GitHub Release + appcast.
- `test/smoke.py` — live end-to-end smoke test (Python stdlib, no Node).

## HQ DASH remux details

- `/dash-hls?url=<mpd>&audio=<default>&audios=<b64 names>` starts (or reuses)
  a multi-audio remux session and returns an HLS master with one audio
  rendition per source track plus a video-only variant. Playlists live under
  `/dash-hls/<key>/stream_<v>/index.m3u8` (`stream_0` = video, `stream_1..N` =
  audio tracks).
- The MPD is fetched with the app User-Agent and its `BaseURL`s are rewritten to
  the addon's local `/dashbase/<key>/<b64>/…` proxy, which fetches DASH segments
  with the right UA and normalizes `*.interkh.com` → `*.showvid.ws`.
- **Parallel source prefetch:** the CDN is latency-bound per connection
  (~0.55 MB/s sequential; 8 workers reached ~13 MB/s, 16 workers ~23 MB/s,
  32 workers ~34 MB/s in a burst test). The addon prefetches the DASH video +
  all-audio segments into the session cache in parallel (default 16 workers),
  so ffmpeg reads locally and remuxes at CPU speed. Measured on a ~58-minute
  episode: first segments ready in ~1–2s; full episode complete and deeply
  seekable in tens of seconds.
- ffmpeg transcodes into **MPEG-TS HLS** with VideoToolbox (`h264_videotoolbox`
  by default, `hevc_videotoolbox` as an option) and `aac_at`, using
  `-var_stream_map` to produce a video-only variant plus one audio-only variant
  per source audio track. Stremio Mac uses libmpv, which cannot seek/resume
  into fMP4 HLS; MPEG-TS seeks correctly. Transcoding runs at roughly
  realtime×10–13 (hardware), so first segments are ready in ~1–2 s and a full
  ~1 h episode finishes in ~4–5 min. Every served media playlist gets
  `#EXT-X-START:TIME-OFFSET=0` while growing and becomes `VOD` once complete so
  mpv resume is authoritative.
- **Audio picker:** the embed exposes per-episode audio names
  (`Eng.Original`, `Оригинальный`, `HDRezka Studio`, …) whose order matches the
  DASH audio streams. The generated HLS master lists all of them as
  `#EXT-X-MEDIA` audio renditions with `NAME`/`LANGUAGE`; the track labelled
  `Original`/`Оригинал` (falling back to English, then track 0) is marked
  `DEFAULT=YES` and placed first in the master so its Stremio track ID
  (`EMBEDDED_0`) is stable across episodes with different track counts.
  Language tags use ISO 639-2 (`eng`, `rus`, `ukr`, …) to match Stremio's
  `audioLanguage` setting (`eng`). Stremio's player shows its native
  audio-track picker. `ZF_AUDIO_INDEX=<n>` overrides the default track.
- **Timeouts:** an active remux with no HLS requests for
  `ZF_IDLE_TIMEOUT_MS` (default 5 min) is killed and its partial folder removed.
  Completed sessions are kept for `ZF_SESSION_TTL_MS` (default 24h) and pruned
  to `ZF_MAX_SESSIONS` (default 4) oldest-first. The source prefetch cache is
  deleted as soon as ffmpeg finishes.
- Sessions are cached in `os.tmpdir()/zetflix-stremio-hls` (max 4) so repeat
  plays start instantly. A completed episode is roughly 1–2.5 GB with H.264 8M
  or about half that with HEVC 4M (depending on length).
- Env overrides: `ZF_FFMPEG`, `ZF_VIDEO_CODEC` (`h264` default / `hevc`),
  `ZF_VIDEO_BITRATE` (`8M` default for H.264 / `4M` default for HEVC),
  `ZF_VIDEO_MAXRATE`, `ZF_VIDEO_BUFSIZE`, `ZF_CACHE_ROOT`, `ZF_MAX_SESSIONS`,
  `ZF_IDLE_TIMEOUT_MS`, `ZF_SESSION_TTL_MS`, `ZF_CLEANUP_INTERVAL_MS` (default
  30000), `ZF_PREFETCH_CONCURRENCY` (default 16; 32 can be faster if your CDN
  allows it).

## Known limitations

- Search returns the first result page (DLE doesn't expose further search
  pages through the same POST in the app's flow).
- All video/audio traffic goes through the addon process because of the
  User-Agent-bound CDN signatures. Fine locally; for a remote host, size the
  box accordingly.
- The first play of an episode takes a few seconds while ffmpeg produces the
  first HLS segments. Deep seeking is limited while the episode is still being
  transcoded (a full ~1 h episode takes ~4–5 min to finish); after that it is
  a normal VOD. Pausing for longer than the idle timeout (5 min) on a
  still-generating episode drops the partial session; completed episodes are
  kept for 24 h.
- HQ remux requires ffmpeg with `h264_videotoolbox`/`hevc_videotoolbox` and
  `aac_at`. The app bundles a static Jellyfin ffmpeg; when running from source
  set `ZF_FFMPEG` or use Stremio's bundled binary.
- HEVC output is supported by Stremio/libmpv and macOS; browsers using hls.js
  may not support HEVC in MPEG-TS, so choose H.264 if you need browser playback.
- Site markup changes can break scrapers; the selectors follow the current
  `article.card` + embed shape.
