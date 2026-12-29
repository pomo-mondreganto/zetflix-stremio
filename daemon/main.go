package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

var version = "1.1.3"

type App struct {
	cfg     *Config
	zetflix *Zetflix
	dash    *DashManager
	client  *http.Client
}

var (
	reCatalogPath = regexp.MustCompile(`^/catalog/(movie|series)/([^/]+?)(/(.+?))?\.json$`)
	reMetaPath    = regexp.MustCompile(`^/meta/(movie|series)/([^/]+?)\.json$`)
	reStreamPath  = regexp.MustCompile(`^/stream/(movie|series)/([^/]+?)\.json$`)
	reDashFile    = regexp.MustCompile(`^/dash-hls/([a-f0-9]{16})/(stream_[0-9]+)/(index\.m3u8|seg_[0-9]{5}\.ts)$`)
	reDashBase    = regexp.MustCompile(`^/dashbase/([a-f0-9]{16})/([A-Za-z0-9_-]+)/(.*)$`)
	reSegNumber   = regexp.MustCompile(`^seg_([0-9]+)\.ts$`)
	reRange       = regexp.MustCompile(`bytes=([0-9]*)-([0-9]*)`)
	rePlaylistURI = regexp.MustCompile(`URI="([^"]*)"`)
	reLineBreak   = regexp.MustCompile(`\r?\n`)
	reJSONSuffix  = regexp.MustCompile(`(?i)\.json$`)
	rePercent3D   = regexp.MustCompile(`(?i)%3d`)
)

func manifest() map[string]any {
	return map[string]any{
		"id":          "org.zetflix.stremio",
		"version":     version,
		"name":        "Zetflix",
		"description": "Фильмы и сериалы Zetflix (zetflix.run) — каталог, поиск и прямые HLS-потоки.",
		"logo":        "https://zetflix.run/templates/zetflix/images/logo.png",
		"background":  "https://zetflix.run/templates/zetflix/images/logo.png",
		"resources": []any{
			"catalog",
			map[string]any{"name": "meta", "types": []string{"movie", "series"}, "idPrefixes": []string{"zf:"}},
			map[string]any{"name": "stream", "types": []string{"movie", "series"}, "idPrefixes": []string{"zf:", "tt"}},
		},
		"types":      []string{"movie", "series"},
		"idPrefixes": []string{"zf:", "tt"},
		"catalogs": []any{
			map[string]any{
				"type": "movie", "id": "zf_films", "name": "Zetflix — Фильмы",
				"extra": []any{map[string]any{"name": "skip", "isRequired": false}},
			},
			map[string]any{
				"type": "series", "id": "zf_series", "name": "Zetflix — Сериалы",
				"extra": []any{map[string]any{"name": "skip", "isRequired": false}},
			},
			map[string]any{
				"type": "movie", "id": "zf_search", "name": "Zetflix — Поиск (фильмы)",
				"extra": []any{map[string]any{"name": "search", "isRequired": false}},
			},
			map[string]any{
				"type": "series", "id": "zf_search", "name": "Zetflix — Поиск (сериалы)",
				"extra": []any{map[string]any{"name": "search", "isRequired": false}},
			},
		},
	}
}

func sendJSON(w http.ResponseWriter, status int, obj any) {
	body, _ := json.Marshal(obj)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "*")
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "max-age=60")
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func sendText(w http.ResponseWriter, text, contentType, cacheControl string) {
	body := []byte(text)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", cacheControl)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func sendHTML(w http.ResponseWriter, html string) {
	body := []byte(html)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func landingPage(manifestURL string) string {
	const page = `<!doctype html>
<html lang="ru">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Zetflix — Stremio addon</title>
  <style>
    body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; background:#0f1115; color:#e8e8ea; margin:0; padding:40px 20px; }
    .wrap { max-width: 720px; margin: 0 auto; }
    h1 { margin: 0 0 8px; font-size: 28px; }
    p { color:#b7b9c0; line-height:1.5; }
    code, a.btn { display:block; background:#1a1d24; border:1px solid #2a2f3a; border-radius:10px; padding:14px 16px; margin:10px 0; word-break:break-all; }
    code { color:#9be7a1; cursor:pointer; }
    a.btn { color:#fff; text-decoration:none; text-align:center; font-weight:600; background:#b91d47; border-color:#b91d47; cursor:pointer; }
    a.btn:hover { filter:brightness(1.08); }
    .muted { font-size:13px; color:#7c808a; }
  </style>
</head>
<body>
  <div class="wrap">
    <h1>Zetflix → Stremio</h1>
    <p>Аддон для просмотра фильмов и сериалов Zetflix в Stremio.</p>
    <a class="btn" id="copy" href="#">Скопировать ссылку на манифест</a>
    <p>Откройте Stremio → Addons → Add addon → <b>Install from URL</b> и вставьте ссылку (обязательно с <code style="display:inline;padding:1px 4px;margin:0;border:0;background:transparent">http://</code>):</p>
    <code id="manifest">__MANIFEST_URL__</code>
    <p class="muted">Нажмите на ссылку, чтобы скопировать её. Этот сервер должен быть доступен с устройства, где запущен Stremio. Потоки отдаются напрямую с CDN источника.</p>
  </div>
  <script>
    const btn = document.getElementById('copy');
    const manifest = document.getElementById('manifest');
    async function copyManifest(e) {
      if (e) e.preventDefault();
      const text = manifest.textContent.trim();
      try {
        await navigator.clipboard.writeText(text);
        btn.textContent = 'Скопировано';
        setTimeout(() => { btn.textContent = 'Скопировать ссылку на манифест'; }, 1600);
      } catch (err) {
        const range = document.createRange();
        range.selectNodeContents(manifest);
        const sel = window.getSelection();
        sel.removeAllRanges();
        sel.addRange(range);
      }
    }
    btn.addEventListener('click', copyManifest);
    manifest.addEventListener('click', copyManifest);
  </script>
</body>
</html>`
	return strings.ReplaceAll(page, "__MANIFEST_URL__", manifestURL)
}

func requestProtoHost(r *http.Request, cfg *Config) (string, string) {
	proto := r.Header.Get("X-Forwarded-Proto")
	if proto == "" {
		proto = "http"
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	if host == "" {
		host = fmt.Sprintf("localhost:%d", cfg.Port)
	}
	return proto, host
}

func parseExtra(extraRaw string, query url.Values) map[string]string {
	out := map[string]string{}
	if extraRaw != "" {
		raw := reJSONSuffix.ReplaceAllString(extraRaw, "")
		vals, _ := url.ParseQuery(raw)
		hasSearch := vals.Has("search")
		hasSkip := vals.Has("skip")
		if !hasSearch && !hasSkip && rePercent3D.MatchString(raw) {
			if decoded, err := url.PathUnescape(raw); err == nil {
				vals, _ = url.ParseQuery(decoded)
			}
		}
		for k, v := range vals {
			if len(v) > 0 {
				out[k] = v[0]
			}
		}
	}
	for k, v := range query {
		if _, exists := out[k]; !exists && len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}

func parseIntPrefix(s string) int {
	s = strings.TrimSpace(s)
	sign := 1
	i := 0
	if strings.HasPrefix(s, "-") {
		sign = -1
		i = 1
	} else if strings.HasPrefix(s, "+") {
		i = 1
	}
	start := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == start {
		return 0
	}
	n, err := strconv.Atoi(s[start:i])
	if err != nil {
		return 0
	}
	return sign * n
}

func isPlaylistResponse(contentType string, body []byte) bool {
	if strings.Contains(strings.ToLower(contentType), "mpegurl") {
		return true
	}
	head := body
	if len(head) > 64 {
		head = head[:64]
	}
	trimmed := strings.TrimLeftFunc(string(head), unicode.IsSpace)
	return strings.HasPrefix(trimmed, "#EXTM3U")
}

func rewritePlaylist(text, upstreamURL, proxyBase string) string {
	base, _ := url.Parse(upstreamURL)
	rewriteURI := func(raw string) string {
		s := strings.TrimSpace(raw)
		if s == "" {
			return s
		}
		if base == nil {
			return s
		}
		ref, err := url.Parse(s)
		if err != nil {
			return s
		}
		abs := base.ResolveReference(ref)
		norm, err := normalizeUpstreamURL(abs.String())
		if err != nil {
			return s
		}
		return proxyBase + "?url=" + encodeURIComponent(norm.String())
	}
	out := rePlaylistURI.ReplaceAllStringFunc(text, func(match string) string {
		m := rePlaylistURI.FindStringSubmatch(match)
		if m == nil {
			return match
		}
		return `URI="` + rewriteURI(m[1]) + `"`
	})
	lines := reLineBreak.Split(out, -1)
	for i, line := range lines {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines[i] = rewriteURI(line)
	}
	return strings.Join(lines, "\n")
}

func (a *App) serveHLSProxy(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("url")
	if raw == "" {
		sendJSON(w, http.StatusBadRequest, map[string]any{"err": "missing url"})
		return
	}
	upstream, err := normalizeUpstreamURL(raw)
	if err != nil {
		sendJSON(w, http.StatusBadRequest, map[string]any{"err": "bad url"})
		return
	}
	if upstream.Scheme != "http" && upstream.Scheme != "https" {
		sendJSON(w, http.StatusBadRequest, map[string]any{"err": "bad protocol"})
		return
	}
	if !isAllowedProxyHost(upstream.Hostname()) {
		sendJSON(w, http.StatusForbidden, map[string]any{"err": "host not allowed"})
		return
	}
	headers := map[string]string{
		"accept":  "*/*",
		"referer": "https://zetflix.run/",
	}
	if rangeHeader := r.Header.Get("Range"); rangeHeader != "" {
		headers["range"] = rangeHeader
	}
	res, err := doFetch(r.Context(), a.client, http.MethodGet, upstream.String(), headers, "", 30*time.Second)
	if err != nil {
		logWarn("[hls] proxy failed: %v", err)
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("bad gateway"))
		return
	}
	contentType := res.Header.Get("Content-Type")
	isPlaylist := strings.Contains(strings.ToLower(contentType), "mpegurl")
	if !isPlaylist {
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Cache-Control", "public, max-age=300")
		for _, h := range []string{"Content-Length", "Content-Range", "Accept-Ranges"} {
			if v := res.Header.Get(h); v != "" {
				w.Header().Set(h, v)
			}
		}
		if w.Header().Get("Content-Length") == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(res.Body)))
		}
		w.WriteHeader(res.Status)
		_, _ = w.Write(res.Body)
		return
	}
	if res.Status < 200 || res.Status >= 300 {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(fmt.Sprintf("upstream %d", res.Status)))
		return
	}
	if !isPlaylistResponse(contentType, res.Body) {
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", strconv.Itoa(len(res.Body)))
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(res.Body)
		return
	}
	baseURL := upstream
	if finalURL, err := url.Parse(res.FinalURL); err == nil {
		if norm, err := normalizeUpstreamURL(finalURL.String()); err == nil {
			baseURL = norm
		}
	}
	proto, host := requestProtoHost(r, a.cfg)
	proxyBase := proto + "://" + host + "/hls"
	rewritten := rewritePlaylist(string(res.Body), baseURL.String(), proxyBase)
	body := []byte(rewritten)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func applyRange(header string, size int64) (int64, int64, int, bool) {
	if header == "" {
		return 0, size - 1, http.StatusOK, true
	}
	m := reRange.FindStringSubmatch(header)
	if m == nil {
		return 0, size - 1, http.StatusOK, true
	}
	start := int64(0)
	end := size - 1
	if m[1] != "" {
		n, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return 0, 0, http.StatusRequestedRangeNotSatisfiable, false
		}
		start = n
	}
	if m[2] != "" {
		n, err := strconv.ParseInt(m[2], 10, 64)
		if err != nil {
			return 0, 0, http.StatusRequestedRangeNotSatisfiable, false
		}
		end = n
	} else if m[1] == "" {
		n, err := strconv.ParseInt(m[2], 10, 64)
		if err != nil {
			n = 0
		}
		start = size - n
		if start < 0 {
			start = 0
		}
	}
	if end >= size {
		end = size - 1
	}
	if start <= end && start >= 0 && start < size {
		return start, end, http.StatusPartialContent, true
	}
	return 0, 0, http.StatusRequestedRangeNotSatisfiable, false
}

func sendBufferWithRange(w http.ResponseWriter, r *http.Request, buf []byte, contentType, cacheControl string) {
	size := int64(len(buf))
	if size == 0 {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", "0")
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Cache-Control", cacheControl)
		w.WriteHeader(http.StatusOK)
		return
	}
	start, end, status, ok := applyRange(r.Header.Get("Range"), size)
	if !ok {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if status == http.StatusRequestedRangeNotSatisfiable {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		w.WriteHeader(status)
		return
	}
	body := buf[start : end+1]
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", cacheControl)
	if status == http.StatusPartialContent {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func serveLocalFile(w http.ResponseWriter, r *http.Request, file, contentType, cacheControl string) {
	st, err := os.Stat(file)
	if err != nil {
		sendJSON(w, http.StatusNotFound, map[string]any{"err": "not found"})
		return
	}
	size := st.Size()
	if size == 0 {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", "0")
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Cache-Control", cacheControl)
		w.WriteHeader(http.StatusOK)
		return
	}
	start, end, status, ok := applyRange(r.Header.Get("Range"), size)
	if !ok {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if status == http.StatusRequestedRangeNotSatisfiable {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		w.WriteHeader(status)
		return
	}
	f, err := os.Open(file)
	if err != nil {
		sendJSON(w, http.StatusNotFound, map[string]any{"err": "not found"})
		return
	}
	defer f.Close()
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		sendJSON(w, http.StatusInternalServerError, map[string]any{"err": "internal error"})
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", cacheControl)
	if status == http.StatusPartialContent {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
	}
	w.WriteHeader(status)
	_, _ = io.CopyN(w, f, end-start+1)
}

func (a *App) serveDashMaster(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	raw := query.Get("url")
	if raw == "" {
		sendJSON(w, http.StatusBadRequest, map[string]any{"err": "missing url"})
		return
	}
	requestedNames := []string{}
	if audiosRaw := query.Get("audios"); audiosRaw != "" {
		if decoded, err := b64urlDecode(audiosRaw); err == nil {
			var parsed []any
			if json.Unmarshal(decoded, &parsed) == nil {
				for _, v := range parsed {
					if v == nil {
						requestedNames = append(requestedNames, "")
					} else {
						requestedNames = append(requestedNames, jsValueToString(v))
					}
				}
			}
		}
	}
	requestedAudio := 0
	if rawAudio := query.Get("audio"); rawAudio != "" {
		if f, err := strconv.ParseFloat(strings.TrimSpace(rawAudio), 64); err == nil && !isNaN(f) && f >= 0 {
			requestedAudio = int(f)
		}
	}
	sess, err := a.dash.ensureSession(r.Context(), raw, requestedAudio, requestedNames)
	if err != nil {
		logWarn("[dash] start failed: %v", err)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(fmt.Sprintf("dash error: %v", err)))
		return
	}
	sess.touch()
	meta := sess.getMeta()
	audioCount := meta.AudioCount
	if audioCount < 0 {
		audioCount = 0
	}
	defaultAudio := 0
	if requestedAudio >= 0 && requestedAudio < audioCount {
		defaultAudio = requestedAudio
	}
	audioNames := mergeAudioNames(meta.AudioNames, requestedNames, audioCount)
	sess.setAudio(audioNames, defaultAudio)
	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = "-"
	}
	logInfo("[dash] %s master (audio %d/%d) origin=%s", sess.Key, defaultAudio, audioCount, origin)

	proto, host := requestProtoHost(r, a.cfg)
	base := proto + "://" + host
	streamBase := fmt.Sprintf("%s/dash-hls/%s", base, sess.Key)
	lines := []string{"#EXTM3U", "#EXT-X-VERSION:3"}

	audioOrder := []int{}
	if audioCount > 0 {
		audioOrder = append(audioOrder, defaultAudio)
	}
	for i := 0; i < audioCount; i++ {
		if i != defaultAudio {
			audioOrder = append(audioOrder, i)
		}
	}
	for _, sourceIndex := range audioOrder {
		name := ""
		if sourceIndex < len(audioNames) {
			name = audioNames[sourceIndex]
		}
		if name == "" {
			name = fmt.Sprintf("Audio %d", sourceIndex+1)
		}
		lang := guessAudioLang(name)
		isDefault := sourceIndex == defaultAudio
		attrs := []string{
			"TYPE=AUDIO",
			`GROUP-ID="aud"`,
			fmt.Sprintf(`NAME="%s"`, hlsAttr(name)),
		}
		if lang != "" {
			attrs = append(attrs, fmt.Sprintf(`LANGUAGE="%s"`, lang))
		}
		attrs = append(attrs, `CHANNELS="2"`)
		if isDefault {
			attrs = append(attrs, "DEFAULT=YES", "AUTOSELECT=YES")
		} else {
			attrs = append(attrs, "DEFAULT=NO", "AUTOSELECT=NO")
		}
		attrs = append(attrs, fmt.Sprintf(`URI="%s/stream_%d/index.m3u8"`, streamBase, sourceIndex+1))
		lines = append(lines, "#EXT-X-MEDIA:"+strings.Join(attrs, ","))
	}

	codecParts := []string{}
	vcodec := meta.VCodec
	if vcodec == "" {
		vcodec = "avc1.640028"
	}
	codecParts = append(codecParts, vcodec)
	if audioCount > 0 {
		codecParts = append(codecParts, "mp4a.40.2")
	}
	bandwidth := meta.Bandwidth
	if bandwidth == 0 {
		bandwidth = 7000000
	}
	if audioCount > 0 {
		bandwidth += 192000
	}
	streamAttrs := []string{fmt.Sprintf("BANDWIDTH=%d", bandwidth)}
	if meta.Width > 0 && meta.Height > 0 {
		streamAttrs = append(streamAttrs, fmt.Sprintf("RESOLUTION=%dx%d", meta.Width, meta.Height))
	}
	if len(codecParts) > 0 {
		streamAttrs = append(streamAttrs, fmt.Sprintf(`CODECS="%s"`, strings.Join(codecParts, ",")))
	}
	if audioCount > 0 {
		streamAttrs = append(streamAttrs, `AUDIO="aud"`)
	}
	lines = append(lines, "#EXT-X-STREAM-INF:"+strings.Join(streamAttrs, ","))
	lines = append(lines, streamBase+"/stream_0/index.m3u8")
	lines = append(lines, "")
	sendText(w, strings.Join(lines, "\n"), "application/vnd.apple.mpegurl", "no-cache")
}

func (a *App) serveDashFile(w http.ResponseWriter, r *http.Request, pathname string) {
	m := reDashFile.FindStringSubmatch(pathname)
	if m == nil {
		sendJSON(w, http.StatusNotFound, map[string]any{"err": "not found"})
		return
	}
	key, streamDir, file := m[1], m[2], m[3]
	sess := a.dash.getSession(key)
	if sess != nil {
		sess.touch()
	}
	var meta DashMeta
	chunked := false
	if sess != nil {
		meta = sess.getMeta()
		chunked = meta.Chunked && meta.Duration > 0
	}
	p := filepath.Join(a.cfg.CacheRoot, key, streamDir, file)
	if file == "index.m3u8" {
		origin := r.Header.Get("Origin")
		if origin == "" {
			origin = "-"
		}
		rangeLog := ""
		if rg := r.Header.Get("Range"); rg != "" {
			rangeLog = " range=" + rg
		}
		logInfo("[dash] %s %s playlist origin=%s%s", key, streamDir, origin, rangeLog)
		if chunked {
			text := syntheticPlaylist(meta.Duration)
			if text != "" {
				sendBufferWithRange(w, r, []byte(text), "application/vnd.apple.mpegurl", "no-cache")
				return
			}
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			sendJSON(w, http.StatusNotFound, map[string]any{"err": "not found"})
			return
		}
		text := string(raw)
		if strings.Contains(text, "#EXT-X-ENDLIST") {
			text = strings.ReplaceAll(text, "#EXT-X-PLAYLIST-TYPE:EVENT", "#EXT-X-PLAYLIST-TYPE:VOD")
		} else if sess != nil && !sess.isAborted() {
			if meta.Duration > 0 {
				if full := syntheticPlaylist(meta.Duration); full != "" {
					text = full
				}
			}
		} else if !strings.Contains(text, "#EXT-X-START:") {
			text = strings.Replace(text, "#EXTM3U", "#EXTM3U\n#EXT-X-START:TIME-OFFSET=0", 1)
		}
		sendBufferWithRange(w, r, []byte(text), "application/vnd.apple.mpegurl", "no-cache")
		return
	}
	waited := false
	if sm := reSegNumber.FindStringSubmatch(file); sm != nil && sess != nil {
		idx, _ := strconv.Atoi(sm[1])
		if chunked {
			chunk := idx / chunkSegments
			totalChunks := totalChunkCount(meta.Duration)
			streamNum, _ := strconv.Atoi(strings.TrimPrefix(streamDir, "stream_"))
			p = filepath.Join(a.cfg.CacheRoot, key, "chunks", strconv.Itoa(chunk), streamDir, file)
			ready := false
			if streamNum == 0 || (meta.AudioCount > 0 && streamNum-1 == meta.DefaultAudio) {
				a.dash.ensureChunk(sess, chunk, totalChunks)
				ready = waitForSegment(r.Context(), sess, p, 30*time.Second)
			} else if streamNum >= 1 && streamNum-1 < meta.AudioCount {
				audioIdx := streamNum - 1
				a.dash.ensureAudioChunk(sess, audioIdx, chunk, totalChunks)
				ready = waitForAudioSegment(r.Context(), sess, audioIdx, chunk, p, 30*time.Second)
			}
			if !ready {
				if _, err := os.Stat(p); err != nil {
					w.Header().Set("Retry-After", "1")
					w.Header().Set("Cache-Control", "no-cache")
					sendJSON(w, http.StatusServiceUnavailable, map[string]any{"err": "segment pending"})
					return
				}
			}
			waited = true
		}
		sess.lastSegMu.Lock()
		if sess.lastSeg == nil {
			sess.lastSeg = map[string]int{}
		}
		prev, seen := sess.lastSeg[streamDir]
		rangeLog := ""
		if rg := r.Header.Get("Range"); rg != "" {
			rangeLog = " range=" + rg
		}
		if !seen || absInt(idx-prev) > 3 {
			logInfo("[dash] %s %s seg %d%s", key, streamDir, idx, rangeLog)
		}
		sess.lastSeg[streamDir] = idx
		sess.lastSegMu.Unlock()
	}
	if !waited && sess != nil {
		_ = waitForSegment(r.Context(), sess, p, 20*time.Second)
	}
	serveLocalFile(w, r, p, "video/mp2t", "public, max-age=3600")
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func (a *App) serveDashBase(w http.ResponseWriter, r *http.Request, pathname string) {
	m := reDashBase.FindStringSubmatch(pathname)
	if m == nil {
		sendJSON(w, http.StatusBadRequest, map[string]any{"err": "bad base"})
		return
	}
	key, b64, tail := m[1], m[2], m[3]
	rawBase, err := b64urlDecode(b64)
	if err != nil {
		sendJSON(w, http.StatusBadRequest, map[string]any{"err": "bad base"})
		return
	}
	baseURL, err := normalizeUpstreamURL(string(rawBase))
	if err != nil {
		sendJSON(w, http.StatusBadRequest, map[string]any{"err": "bad base"})
		return
	}
	if !isAllowedProxyHost(baseURL.Hostname()) {
		sendJSON(w, http.StatusForbidden, map[string]any{"err": "host not allowed"})
		return
	}
	baseStr := baseURL.String()
	if !strings.HasSuffix(baseStr, "/") {
		baseStr += "/"
	}
	target := baseStr + tail
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	ctx := r.Context()
	if sess := a.dash.getSession(key); sess != nil {
		ctx = sess.ctx
	}
	file, err := a.dash.fetchSourceToCache(ctx, key, target)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			logWarn("[dashbase] failed: %v", err)
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("bad gateway"))
		return
	}
	serveLocalFile(w, r, file, "application/octet-stream", "public, max-age=300")
}

func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.handle(w, r)
}

func (a *App) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	pathname := r.URL.EscapedPath()
	if r.Method == http.MethodHead && (pathname == "/hls" || pathname == "/dash-hls") {
		origin := r.Header.Get("Origin")
		if origin == "" {
			origin = "-"
		}
		logInfo("[req] HEAD %s origin=%s ua=%s", pathname, origin, truncateBytes(r.Header.Get("User-Agent"), 48))
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method != http.MethodGet {
		sendJSON(w, http.StatusMethodNotAllowed, map[string]any{"err": "method not allowed"})
		return
	}
	if pathname == "/" || pathname == "/manifest.json" ||
		strings.HasPrefix(pathname, "/catalog/") || strings.HasPrefix(pathname, "/meta/") ||
		strings.HasPrefix(pathname, "/stream/") {
		logTarget := pathname
		if r.URL.RawQuery != "" {
			logTarget += "?" + r.URL.RawQuery
		}
		logInfo("[req] %s %s", r.Method, logTarget)
	}

	if pathname == "/" || pathname == "/index.html" {
		proto, host := requestProtoHost(r, a.cfg)
		sendHTML(w, landingPage(proto+"://"+host+"/manifest.json"))
		return
	}
	if pathname == "/health" {
		sendJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if pathname == "/manifest.json" {
		sendJSON(w, http.StatusOK, manifest())
		return
	}
	if pathname == "/hls" {
		a.serveHLSProxy(w, r)
		return
	}
	if pathname == "/dash-hls" {
		a.serveDashMaster(w, r)
		return
	}
	if strings.HasPrefix(pathname, "/dash-hls/") {
		a.serveDashFile(w, r, pathname)
		return
	}
	if strings.HasPrefix(pathname, "/dashbase/") {
		a.serveDashBase(w, r, pathname)
		return
	}

	if m := reCatalogPath.FindStringSubmatch(pathname); m != nil {
		kind, rawID, extraRaw := m[1], m[2], m[4]
		id := safeDecode(rawID)
		extra := parseExtra(extraRaw, r.URL.Query())
		search := ""
		if v, ok := extra["search"]; ok {
			search = strings.TrimSpace(v)
		}
		skip := parseIntPrefix(extra["skip"])
		var items []Meta
		var err error
		switch {
		case id == "zf_search":
			items, err = a.zetflix.getCatalog(r.Context(), kind, search, skip)
		case id == "zf_films" && kind == "movie":
			items, err = a.zetflix.getCatalog(r.Context(), "movie", "", skip)
		case id == "zf_series" && kind == "series":
			items, err = a.zetflix.getCatalog(r.Context(), "series", "", skip)
		default:
			items = []Meta{}
		}
		if err != nil {
			logWarn("[catalog] %s/%s failed: %v", kind, id, err)
			items = []Meta{}
		}
		if items == nil {
			items = []Meta{}
		}
		sendJSON(w, http.StatusOK, map[string]any{"metas": items})
		return
	}

	if m := reMetaPath.FindStringSubmatch(pathname); m != nil {
		kind, rawID := m[1], m[2]
		id := safeDecode(rawID)
		meta, err := a.zetflix.getMeta(r.Context(), kind, id)
		if err != nil {
			logWarn("[meta] %s/%s failed: %v", kind, id, err)
			sendJSON(w, http.StatusNotFound, map[string]any{"meta": nil})
			return
		}
		if meta == nil {
			sendJSON(w, http.StatusNotFound, map[string]any{"meta": nil})
			return
		}
		sendJSON(w, http.StatusOK, map[string]any{"meta": meta})
		return
	}

	if m := reStreamPath.FindStringSubmatch(pathname); m != nil {
		kind, rawID := m[1], m[2]
		id := safeDecode(rawID)
		proto, host := requestProtoHost(r, a.cfg)
		streams := a.zetflix.getStreams(r.Context(), kind, id, proto+"://"+host)
		if streams == nil {
			streams = []Stream{}
		}
		sendJSON(w, http.StatusOK, map[string]any{"streams": streams})
		return
	}

	sendJSON(w, http.StatusNotFound, map[string]any{"err": "not found"})
}

func cleanupLoop(ctx context.Context, dash *DashManager, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			dash.cleanup()
		}
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg := loadConfig()
	client := &http.Client{}
	zet := newZetflix(cfg, client)
	dash := newDashManager(cfg, client, ctx)
	dash.initCache()
	go cleanupLoop(ctx, dash, cfg.CleanupInterval)

	app := &App{cfg: cfg, zetflix: zet, dash: dash, client: client}

	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		logWarn("listen failed on %s: %v", addr, err)
		os.Exit(1)
	}
	server := &http.Server{
		Handler: app,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logWarn("[server] serve error: %v", err)
			stop()
		}
	}()

	logInfo("Zetflix Stremio addon listening on http://localhost:%d", cfg.Port)
	logInfo("Manifest: http://localhost:%d/manifest.json", cfg.Port)

	<-ctx.Done()
	dash.killAll()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
}
