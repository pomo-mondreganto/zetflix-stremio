package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func testCfg() *Config {
	tz, _ := time.LoadLocation("Europe/Moscow")
	if tz == nil {
		tz = time.UTC
	}
	return &Config{
		Port: 7077, Host: "127.0.0.1",
		VideoCodec: "h264", VideoBitrate: "8M", VideoVCodecString: "avc1.640028",
		VideoEncoder: "h264_videotoolbox", VideoVCodecTag: "avc1",
		VideoMaxrate: "10M", VideoBufsize: "16M",
		CacheRoot: "/tmp/zf-test", MaxSessions: 4,
		IdleTimeout: 5 * time.Minute, SessionTTL: 24 * time.Hour,
		CleanupInterval: 30 * time.Second, PrefetchWorkers: 4, ChunkWorkers: 2,
		Timezone: tz, BaseURL: "https://zetflix.run/",
	}
}

func TestVideoIDs(t *testing.T) {
	base := "zf:" + b64urlEncode([]byte("20393-dekster.html"))
	id := decodeID(base)
	if id == nil || id.Path != "/20393-dekster.html" || id.BaseID != base {
		t.Fatalf("decodeID base: %+v", id)
	}
	ep := decodeID(base + ":s2:e4")
	if ep == nil || ep.Season == nil || *ep.Season != 2 || ep.Episode == nil || *ep.Episode != 4 {
		t.Fatalf("decodeID episode: %+v", ep)
	}
	tt := parseVideoID("tt33043892:2:2")
	if tt == nil || tt.Source != "tt" || tt.IMDbID != "tt33043892" || *tt.Season != 2 || *tt.Episode != 2 {
		t.Fatalf("parseVideoID tt: %+v", tt)
	}
	bad := parseVideoID("nope")
	if bad != nil {
		t.Fatalf("expected nil, got %+v", bad)
	}
}

func TestParseEmbed(t *testing.T) {
	html := `
	<script>
	window.player = {
	  seasons: [
	    {"season": 2, "blocked": false, "episodes": [
	      {"episode": 4, "title": "Серия 4", "hls": "https://cdn/e4.m3u8", "dash": "https://cdn/e4.mpd",
	       "audio": {"names": ["HDRezka Studio", "Eng.Original"]}}
	    ]},
	    {"season": 1, "blocked": true, "episodes": [{"episode": 1, "hls": "https://cdn/x.m3u8"}]}
	  ],
	  source: { hls: "https://cdn/movie.m3u8", dash: "https://cdn/movie.mpd" },
	  audio: {"names": ["Film Audio"]}
	};
	</script>`
	data := parseEmbed(html)
	if len(data.Seasons) != 1 || data.Seasons[0].Season != 2 {
		t.Fatalf("seasons: %+v", data.Seasons)
	}
	if len(data.Seasons[0].Episodes) != 1 {
		t.Fatalf("episodes: %+v", data.Seasons[0].Episodes)
	}
	ep := data.Seasons[0].Episodes[0]
	if ep.Episode != 4 || ep.Title != "Серия 4" || ep.Dash != "https://cdn/e4.mpd" {
		t.Fatalf("episode: %+v", ep)
	}
	if data.MovieHLS != "https://cdn/movie.m3u8" || data.MovieDash != "https://cdn/movie.mpd" {
		t.Fatalf("movie urls: %+v", data)
	}
	names := audioNamesFromInfo(ep.Audio)
	if len(names) != 2 || names[1] != "Eng.Original" {
		t.Fatalf("audio names: %+v", names)
	}
	if data.MovieAudio == nil {
		t.Fatalf("movie audio missing")
	}
}

func TestParseCardsAndDetail(t *testing.T) {
	html := `
	<html><head>
	<meta property="og:title" content="Декстер: Воскрешение (сериал, 1,2 сезон) смотреть онлайн">
	<meta property="og:image" content="https://28dec.zet-flix.online/uploads/posts/dexter.jpg">
	<meta name="description" content="Описание">
	</head><body>
	<a href="/xfsearch/year/2025/">2025</a>
	<a href="/xfsearch/janre/drama/">Драма</a>
	<article class="card">
	  <a class="card__img" href="/20393-dekster.html"><img data-src="https://28dec.zet-flix.online/uploads/posts/dexter.jpg" alt="Декстер: Воскрешение"></a>
	  <h2><a href="/20393-dekster.html">Декстер: Воскрешение</a></h2>
	  <div>Год выпуска: 2025</div>
	</article>
	</body></html>`
	items := parseCards(html, "https://zetflix.run/serialis/", "series")
	if len(items) != 1 {
		t.Fatalf("items: %+v", items)
	}
	it := items[0]
	if it.Name != "Декстер: Воскрешение" || it.Type != "series" || it.Year == nil || *it.Year != 2025 {
		t.Fatalf("item: %+v", it)
	}
	if it.Poster == nil || *it.Poster != "https://zetimage.net/uploads/posts/dexter.jpg" {
		t.Fatalf("poster: %v", it.Poster)
	}
	info := parseDetail(html, "https://zetflix.run/20393-dekster.html", "series")
	if info.Title != "Декстер: Воскрешение" || info.Year == nil || *info.Year != 2025 {
		t.Fatalf("detail: %+v", info)
	}
	if len(info.Genres) != 1 || info.Genres[0] != "Драма" {
		t.Fatalf("genres: %+v", info.Genres)
	}
}

func TestDatedBase(t *testing.T) {
	cfg := testCfg()
	b := datedBase(0, cfg.Timezone)
	if !strings.HasPrefix(b, "https://") || !strings.HasSuffix(b, ".zet-flix.online/") {
		t.Fatalf("dated base: %q", b)
	}
}

func TestMpdDurationAndSyntheticPlaylist(t *testing.T) {
	if got := parseMpdDuration(`<MPD mediaPresentationDuration="PT1H2M3.5S">`); got < 3723.49 || got > 3723.51 {
		t.Fatalf("duration=%v", got)
	}
	if got := parseMpdDuration(`<MPD mediaPresentationDuration="PT3643.555908S">`); got < 3643.55 || got > 3643.56 {
		t.Fatalf("duration=%v", got)
	}
	for _, tc := range []struct {
		dur  float64
		segs int
	}{{3643.555908, 910}, {3494.740967, 873}, {10356.970703, 2587}} {
		pl := syntheticPlaylist(tc.dur)
		if !strings.Contains(pl, "#EXT-X-ENDLIST") || !strings.HasPrefix(pl, "#EXTM3U") {
			t.Fatalf("bad playlist: %s", pl[:80])
		}
		if n := strings.Count(pl, ".ts\n"); n != tc.segs {
			t.Fatalf("duration %.3f: segments=%d want %d", tc.dur, n, tc.segs)
		}
	}
}

func TestDashSessionKey(t *testing.T) {
	cfg := testCfg()
	cfg.VideoCodec = "hevc"
	cfg.VideoBitrate = "4M"
	key, err := dashSessionKey("https://hye1eaipby4w.interkh.com/11_26/22/10/E4J6YNLS/1293581.mpd?x=1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if key != "17b800afe5b77e94" {
		t.Fatalf("key = %s", key)
	}
}

func TestParseAndRewriteMPD(t *testing.T) {
	mpd := `<?xml version="1.0"?>
	<MPD><BaseURL>https://hye1eaipby4w.interkh.com/path/</BaseURL>
	<Period><AdaptationSet mimeType="video/mp4">
	<Representation id="v1" mimeType="video/mp4" width="1920" height="800" bandwidth="5000000" codecs="vp09.00.40.08">
	<SegmentTemplate initialization="init-$RepresentationID$.mp4" media="seg-$Number$.m4s" startNumber="1">
	<SegmentTimeline><S t="0" d="4000" r="1"/></SegmentTimeline>
	</SegmentTemplate></Representation></AdaptationSet>
	<AdaptationSet mimeType="audio/mp4">
	<Representation id="a1" mimeType="audio/mp4" bandwidth="128000"><SegmentTemplate initialization="a-init.mp4" media="a-$Number$.m4s" startNumber="1"><SegmentTimeline><S t="0" d="4000" r="1"/></SegmentTimeline></SegmentTemplate></Representation>
	<Representation id="a2" mimeType="audio/mp4" bandwidth="128000"><SegmentTemplate initialization="b-init.mp4" media="b-$Number$.m4s" startNumber="1"><SegmentTimeline><S t="0" d="4000" r="1"/></SegmentTimeline></SegmentTemplate></Representation>
	</AdaptationSet></Period></MPD>`
	urls, audioCount := parsePrefetchURLs(mpd, "https://hye1eaipby4w.interkh.com/path/manifest.mpd")
	if audioCount != 2 {
		t.Fatalf("audioCount=%d", audioCount)
	}
	if len(urls) == 0 {
		t.Fatalf("no urls")
	}
	for _, u := range urls {
		if strings.Contains(u, "interkh.com") {
			t.Fatalf("host not normalized: %s", u)
		}
		if !strings.HasPrefix(u, "https://hye1eaipby4w.showvid.ws/path/") {
			t.Fatalf("bad url: %s", u)
		}
	}
	rewritten, replaced := rewriteMPD(mpd, "https://hye1eaipby4w.interkh.com/path/manifest.mpd", "http://127.0.0.1:7077", "0123456789abcdef")
	if replaced != 1 || strings.Contains(rewritten, "interkh.com") || !strings.Contains(rewritten, "/dashbase/0123456789abcdef/") {
		t.Fatalf("rewrite: replaced=%d %s", replaced, rewritten)
	}
	m := reBaseURL.FindStringSubmatch(rewritten)
	if m == nil {
		t.Fatal("base url missing")
	}
}

func TestRewritePlaylist(t *testing.T) {
	text := "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\nseg1.ts\nhttps://abc.interkh.com/x/seg2.ts\n"
	out := rewritePlaylist(text, "https://abc.showvid.ws/path/index.m3u8", "http://127.0.0.1:7077/hls")
	if !strings.Contains(out, `URI="http://127.0.0.1:7077/hls?url=`) {
		t.Fatalf("key uri: %s", out)
	}
	if !strings.Contains(out, "http://127.0.0.1:7077/hls?url=") || strings.Contains(out, "interkh.com") {
		t.Fatalf("playlist: %s", out)
	}
}

func TestRangeAndPlaylistDetection(t *testing.T) {
	start, end, status, ok := applyRange("", 100)
	if !ok || start != 0 || end != 99 || status != 200 {
		t.Fatalf("no range: %d %d %d %v", start, end, status, ok)
	}
	start, end, status, ok = applyRange("bytes=10-19", 100)
	if !ok || start != 10 || end != 19 || status != 206 {
		t.Fatalf("range: %d %d %d %v", start, end, status, ok)
	}
	_, _, status, ok = applyRange("bytes=200-300", 100)
	if ok || status != 416 {
		t.Fatalf("bad range: %d %v", status, ok)
	}
	if !isPlaylistResponse("", []byte("  #EXTM3U\n")) || isPlaylistResponse("video/mp2t", []byte("abc")) {
		t.Fatal("playlist detection")
	}
}

func TestAudioHelpers(t *testing.T) {
	names := []string{"HDRezka Studio", "Eng.Original"}
	if guessAudioLang(names[0]) != "rus" || guessAudioLang(names[1]) != "eng" {
		t.Fatal("guessAudioLang")
	}
	cfg := testCfg()
	info := map[string]any{"names": []any{"HDRezka Studio", "Eng.Original"}}
	if idx := preferredAudioIndex(cfg, info); idx != 1 {
		t.Fatalf("preferred=%d", idx)
	}
	merged := mergeAudioNames([]string{"stored"}, []string{""}, 2)
	if len(merged) != 2 || merged[0] != "Audio 1" || merged[1] != "Audio 2" {
		t.Fatalf("merged: %+v", merged)
	}
}

func TestParseExtra(t *testing.T) {
	extra := parseExtra("search%3D%D0%94%D0%B5%D0%BA%D1%81%D1%82%D0%B5%D1%80", url.Values{})
	if extra["search"] != "Декстер" {
		t.Fatalf("extra: %+v", extra)
	}
	extra = parseExtra("", url.Values{"skip": {"12"}})
	if extra["skip"] != "12" {
		t.Fatalf("query extra: %+v", extra)
	}
}

func TestNormalizeAndHelpers(t *testing.T) {
	u, err := normalizeUpstreamURL("https://abc.interkh.com/x?y=1")
	if err != nil || u.Hostname() != "abc.showvid.ws" || u.Path != "/x" {
		t.Fatalf("normalize: %v %v", u, err)
	}
	if got := encodeURIComponent("a b&c"); got != "a%20b%26c" {
		t.Fatalf("encodeURIComponent=%s", got)
	}
	if got := safeDecode("tt33043892%3A2%3A2"); got != "tt33043892:2:2" {
		t.Fatalf("safeDecode=%s", got)
	}
	body, _ := json.Marshal(map[string]any{"ok": true})
	if !strings.Contains(string(body), "true") {
		t.Fatal("json")
	}
}

func TestFetchRequiresContext(t *testing.T) {
	// Sanity: doFetch rejects a nil context instead of silently using Background.
	if _, err := doFetch(nil, &http.Client{}, "GET", "http://127.0.0.1:1", nil, "", time.Second); err == nil || !strings.Contains(err.Error(), "nil context") {
		t.Fatalf("expected nil-context error, got %v", err)
	}
}
