package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
)

const (
	pageTTL  = 5 * time.Minute
	embedTTL = 3 * time.Minute
)

var (
	re404           = regexp.MustCompile(`(?i)<title>\s*404\s+Not\s+Found\s*</title>`)
	reZFId          = regexp.MustCompile(`^zf:([A-Za-z0-9_-]+)(:s([0-9]+):e([0-9]+))?$`)
	reTTId          = regexp.MustCompile(`^(tt[0-9]+)(:([0-9]+):([0-9]+))?$`)
	reSeriesText    = regexp.MustCompile(`(?i)сезон|серия|сериал`)
	reSeriesPath    = regexp.MustCompile(`(?i)(-zs\.|serial|dorama)`)
	reBadPath       = regexp.MustCompile(`/(page|xfsearch|search|uploads|templates|engine)/`)
	reYear          = regexp.MustCompile(`(?i)(Год\s+выпуска|Год|Годы)[^0-9]{0,20}([0-9]{4})`)
	reParenYear     = regexp.MustCompile(`\(([0-9]{4})\)`)
	reTitleClean    = regexp.MustCompile(`(?i)\s*\([^)]*(сериал|фильм|мультфильм|сезон|серии)[^)]*\).*$`)
	reWatchOnline   = regexp.MustCompile(`(?i)\s*смотреть онлайн.*$`)
	reHTTP          = regexp.MustCompile(`(?i)^https?:`)
	reDataURI       = regexp.MustCompile(`(?i)^data:`)
	reHLSInline     = regexp.MustCompile(`\bhls\s*:\s*"([^"]+)"`)
	reDashInline    = regexp.MustCompile(`\bdash\s*:\s*"([^"]+)"`)
	reDashaInline   = regexp.MustCompile(`\bdasha\s*:\s*"([^"]+)"`)
	reHLSFull       = regexp.MustCompile(`\bhls\s*:\s*"(https?://[^"]+)"`)
	reDashFull      = regexp.MustCompile(`\bdash\s*:\s*"(https?://[^"]+)"`)
	reNonTitle      = regexp.MustCompile(`[^\p{L}\p{Nd}]+`)
	reOriginalAudio = regexp.MustCompile(`(?i)original|оригинал`)
	reEnglishAudio  = regexp.MustCompile(`(?i)\b(eng|english|англ)`)
	reSplitTitle    = regexp.MustCompile(`[:：\-–—]`)
	reSearchYear    = regexp.MustCompile(`([0-9]{4})`)
)

type Meta struct {
	ID          string  `json:"id"`
	Type        string  `json:"type"`
	Name        string  `json:"name"`
	Poster      *string `json:"poster"`
	PosterShape string  `json:"posterShape"`
	Year        *int    `json:"year,omitempty"`
}

type Video struct {
	ID        string  `json:"id"`
	Title     string  `json:"title"`
	Season    int     `json:"season"`
	Episode   int     `json:"episode"`
	Thumbnail *string `json:"thumbnail,omitempty"`
}

type MetaDetail struct {
	ID          string   `json:"id"`
	Type        string   `json:"type"`
	Name        string   `json:"name"`
	Poster      *string  `json:"poster"`
	Background  *string  `json:"background"`
	PosterShape string   `json:"posterShape"`
	Description string   `json:"description"`
	Year        *int     `json:"year,omitempty"`
	Genres      []string `json:"genres,omitempty"`
	Videos      []Video  `json:"videos,omitempty"`
}

type BehaviorHints struct {
	BingeGroup string `json:"bingeGroup,omitempty"`
}

type Stream struct {
	Name          string         `json:"name"`
	Title         string         `json:"title"`
	URL           string         `json:"url"`
	BehaviorHints *BehaviorHints `json:"behaviorHints,omitempty"`
}

type Page struct {
	URL  string
	HTML string
	Base string
}

type VideoID struct {
	Source  string
	IMDbID  string
	BaseID  string
	Path    string
	Season  *int
	Episode *int
}

type Episode struct {
	Episode  int
	Title    string
	HLS      string
	Dash     string
	Duration float64
	SourceID any
	Audio    any
}

type Season struct {
	Season   int
	Episodes []Episode
}

type EmbedData struct {
	Seasons    []Season
	MovieHLS   string
	MovieDash  string
	MovieAudio map[string]any
}

type DetailInfo struct {
	Title       string
	Poster      *string
	Description string
	Year        *int
	Genres      []string
	Type        string
}

type Zetflix struct {
	cfg      *Config
	client   *http.Client
	pages    *Cache[Page]
	embeds   *Cache[string]
	searches *Cache[[]Meta]
	cinemeta *Cache[map[string]any]
	baseMu   sync.RWMutex
	base     string
}

func newZetflix(cfg *Config, client *http.Client) *Zetflix {
	return &Zetflix{
		cfg:      cfg,
		client:   client,
		pages:    newCache[Page](),
		embeds:   newCache[string](),
		searches: newCache[[]Meta](),
		cinemeta: newCache[map[string]any](),
		base:     cfg.BaseURL,
	}
}

func (z *Zetflix) activeBase() string {
	z.baseMu.RLock()
	defer z.baseMu.RUnlock()
	return z.base
}

func (z *Zetflix) setActiveBase(base string) {
	z.baseMu.Lock()
	z.base = base
	z.baseMu.Unlock()
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func intPtr(n int) *int {
	return &n
}

func absURL(href, base string) (string, bool) {
	if href == "" {
		return "", false
	}
	b, err := url.Parse(base)
	if err != nil {
		return "", false
	}
	ref, err := url.Parse(href)
	if err != nil {
		return "", false
	}
	return b.ResolveReference(ref).String(), true
}

func normalizeImage(src, pageURL string) *string {
	abs, ok := absURL(src, pageURL)
	if !ok {
		return nil
	}
	if u, err := url.Parse(abs); err == nil {
		if strings.HasSuffix(strings.ToLower(u.Hostname()), "zet-flix.online") && strings.HasPrefix(u.Path, "/uploads/") {
			out := "https://zetimage.net" + u.Path
			if u.RawQuery != "" {
				out += "?" + u.RawQuery
			}
			return &out
		}
	}
	return &abs
}

func isDetailURL(href, pageURL string) bool {
	if href == "" {
		return false
	}
	if !reHTTP.MatchString(href) {
		if strings.HasPrefix(href, "/") {
			abs, ok := absURL(href, pageURL)
			if !ok {
				return false
			}
			href = abs
		} else {
			return false
		}
	}
	u, err := url.Parse(href)
	if err != nil {
		return false
	}
	p := u.Path
	if p == "/" || strings.HasSuffix(p, "/film/") {
		return false
	}
	if reBadPath.MatchString(p) {
		return false
	}
	if strings.HasSuffix(p, ".html") {
		return true
	}
	segs := 0
	for _, part := range strings.Split(p, "/") {
		if part != "" {
			segs++
		}
	}
	return segs >= 2
}

func encodePathID(pathname string) string {
	clean := strings.TrimLeft(pathname, "/")
	return "zf:" + b64urlEncode([]byte(clean))
}

func decodeID(id string) *VideoID {
	if !strings.HasPrefix(id, "zf:") {
		return nil
	}
	m := reZFId.FindStringSubmatch(id)
	if m == nil {
		return nil
	}
	raw, err := b64urlDecode(m[1])
	if err != nil || len(raw) == 0 {
		return nil
	}
	path := "/" + strings.TrimLeft(string(raw), "/")
	out := &VideoID{Source: "zf", Path: path, BaseID: "zf:" + m[1]}
	if m[2] != "" {
		season, _ := strconv.Atoi(m[3])
		episode, _ := strconv.Atoi(m[4])
		out.Season = &season
		out.Episode = &episode
	}
	return out
}

func parseVideoID(id string) *VideoID {
	if zf := decodeID(id); zf != nil {
		return zf
	}
	m := reTTId.FindStringSubmatch(id)
	if m == nil {
		return nil
	}
	out := &VideoID{Source: "tt", IMDbID: m[1], BaseID: m[1]}
	if m[2] != "" {
		season, _ := strconv.Atoi(m[3])
		episode, _ := strconv.Atoi(m[4])
		out.Season = &season
		out.Episode = &episode
	}
	return out
}

func inferKind(text, pathname string) string {
	hay := text + " " + pathname
	if reSeriesText.MatchString(hay) {
		return "series"
	}
	if reSeriesPath.MatchString(pathname) {
		return "series"
	}
	return "movie"
}

func parseCards(html, pageURL, defaultKind string) []Meta {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return nil
	}
	items := []Meta{}
	seen := map[string]bool{}

	push := func(article, linkEl *goquery.Selection) {
		var href, alt, imgRaw, articleText string
		var img *goquery.Selection
		var title string

		if article != nil {
			a := article.Find("h2 a[href], a.card__img[href], a[href]").First()
			href, _ = a.Attr("href")
			img = article.Find("img").First()
			if img.Length() > 0 {
				alt, _ = img.Attr("alt")
			}
			title = cleanupText(alt)
			if title == "" {
				title = cleanupText(article.Find("h2 a, .card__title").First().Text())
			}
			if title == "" {
				t, _ := article.Attr("title")
				title = cleanupText(t)
			}
			articleText = article.Text()
		} else if linkEl != nil {
			href, _ = linkEl.Attr("href")
			img = linkEl.Find("img").First()
			if img.Length() > 0 {
				alt, _ = img.Attr("alt")
			}
			title = cleanupText(alt)
			if title == "" {
				t, _ := linkEl.Attr("title")
				title = cleanupText(t)
			}
			if title == "" {
				title = cleanupText(linkEl.Find("h2, .card__title").First().Text())
			}
		}

		abs, ok := absURL(href, pageURL)
		if !ok || !isDetailURL(abs, pageURL) {
			return
		}
		u, err := url.Parse(abs)
		if err != nil {
			return
		}
		pathname := u.Path
		if seen[pathname] {
			return
		}
		if utf8.RuneCountInString(title) < 2 {
			return
		}

		if img != nil && img.Length() > 0 {
			for _, attr := range []string{"data-src", "data-lazy-src", "src"} {
				if v, ok := img.Attr(attr); ok && v != "" {
					imgRaw = v
					break
				}
			}
		}
		var poster *string
		if imgRaw != "" && !reDataURI.MatchString(imgRaw) {
			poster = normalizeImage(imgRaw, pageURL)
		}

		var year *int
		if article != nil {
			text := cleanupText(articleText)
			if m := reYear.FindStringSubmatch(text); m != nil {
				if n, err := strconv.Atoi(m[2]); err == nil {
					year = &n
				}
			}
		}
		if year == nil {
			if m := reParenYear.FindStringSubmatch(title); m != nil {
				if n, err := strconv.Atoi(m[1]); err == nil {
					year = &n
				}
			}
		}

		kind := defaultKind
		if kind == "" {
			kind = inferKind(title+" "+articleText, pathname)
		}
		seen[pathname] = true
		items = append(items, Meta{
			ID:          encodePathID(pathname),
			Type:        kind,
			Name:        title,
			Poster:      poster,
			PosterShape: "poster",
			Year:        year,
		})
	}

	cards := doc.Find("article.card")
	if cards.Length() > 0 {
		cards.Each(func(_ int, s *goquery.Selection) { push(s, nil) })
	} else {
		var root *goquery.Selection
		for _, sel := range []string{"#dle-content", "main", ".main-content", ".content"} {
			r := doc.Find(sel).First()
			if r.Length() > 0 {
				root = r
				break
			}
		}
		if root == nil {
			root = doc.Find("body")
		}
		if root.Length() > 0 {
			root.Find("a[href]").Each(func(_ int, s *goquery.Selection) {
				if s.Find("img").Length() > 0 {
					push(nil, s)
				}
			})
		}
	}
	return items
}

func parseDetail(html, pageURL, kind string) DetailInfo {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return DetailInfo{Type: kind}
	}
	ogTitle, _ := doc.Find(`meta[property="og:title"]`).First().Attr("content")
	title := cleanupText(ogTitle)
	if title == "" {
		title = cleanupText(doc.Find("h1").First().Text())
	}
	if title == "" {
		title = cleanupText(doc.Find("title").First().Text())
	}
	origTitle := title
	title = reTitleClean.ReplaceAllString(title, "")
	title = reWatchOnline.ReplaceAllString(title, "")
	title = strings.TrimSpace(title)
	if title == "" {
		title = origTitle
	}

	ogImage, _ := doc.Find(`meta[property="og:image"]`).First().Attr("content")
	if ogImage == "" {
		ogImage, _ = doc.Find(`meta[name="twitter:image"]`).First().Attr("content")
	}
	poster := normalizeImage(ogImage, pageURL)

	desc, _ := doc.Find(`meta[name="description"]`).First().Attr("content")
	description := cleanupText(desc)
	if description == "" {
		ogDesc, _ := doc.Find(`meta[property="og:description"]`).First().Attr("content")
		description = cleanupText(ogDesc)
	}

	var year *int
	yearLink := cleanupText(doc.Find(`a[href*="/xfsearch/year/"]`).First().Text())
	if m := reSearchYear.FindStringSubmatch(yearLink); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			year = &n
		}
	}
	if year == nil {
		text := cleanupText(doc.Find(".pmovie__info, .movie-info, body").Text())
		if m := reYear.FindStringSubmatch(text); m != nil {
			if n, err := strconv.Atoi(m[2]); err == nil {
				year = &n
			}
		}
	}
	if year == nil {
		if m := reParenYear.FindStringSubmatch(doc.Find("title").First().Text()); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				year = &n
			}
		}
	}

	genres := []string{}
	seenGenres := map[string]bool{}
	doc.Find(`a[href*="/xfsearch/janre/"]`).Each(func(_ int, s *goquery.Selection) {
		g := cleanupText(s.Text())
		if g != "" && !seenGenres[g] {
			seenGenres[g] = true
			genres = append(genres, g)
		}
	})

	return DetailInfo{
		Title:       title,
		Poster:      poster,
		Description: description,
		Year:        year,
		Genres:      genres,
		Type:        kind,
	}
}

func extractBalanced(source, marker string, openChar, closeChar byte) (string, bool) {
	markerIdx := strings.Index(source, marker)
	if markerIdx < 0 {
		return "", false
	}
	relStart := strings.IndexByte(source[markerIdx+len(marker):], openChar)
	if relStart < 0 {
		return "", false
	}
	start := markerIdx + len(marker) + relStart
	depth := 0
	inStr := false
	escaped := false
	for i := start; i < len(source); i++ {
		ch := source[i]
		if inStr {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inStr = false
			}
		} else if ch == '"' {
			inStr = true
		} else if ch == openChar {
			depth++
		} else if ch == closeChar {
			depth--
			if depth == 0 {
				return source[start : i+1], true
			}
		}
	}
	return "", false
}

func parseEmbed(html string) EmbedData {
	var out EmbedData

	if raw, ok := extractBalanced(html, "seasons:", '[', ']'); ok {
		var arr []map[string]any
		if err := json.Unmarshal([]byte(raw), &arr); err == nil {
			seasons := []Season{}
			for _, s := range arr {
				if s == nil || jsTruthy(s["blocked"]) {
					continue
				}
				seasonNum := int(jsNumber(s["season"]))
				epsRaw, _ := s["episodes"].([]any)
				eps := []Episode{}
				for i, ev := range epsRaw {
					e, ok := ev.(map[string]any)
					if !ok || e == nil {
						continue
					}
					urlOf := func(v any) string {
						s, ok := v.(string)
						if ok && reHTTP.MatchString(s) {
							return s
						}
						return ""
					}
					ep := Episode{
						Episode:  int(jsNumber(e["episode"])),
						Title:    cleanupText(jsStringValue(e["title"])),
						HLS:      urlOf(e["hls"]),
						Duration: jsNumber(e["duration"]),
						SourceID: e["id"],
						Audio:    e["audio"],
					}
					if ep.Episode == 0 {
						ep.Episode = i + 1
					}
					ep.Dash = urlOf(e["dash"])
					if ep.Dash == "" {
						ep.Dash = urlOf(e["dasha"])
					}
					if ep.HLS == "" && ep.Dash == "" {
						continue
					}
					eps = append(eps, ep)
				}
				if len(eps) > 0 {
					seasons = append(seasons, Season{Season: seasonNum, Episodes: eps})
				}
			}
			sort.SliceStable(seasons, func(i, j int) bool { return seasons[i].Season < seasons[j].Season })
			if len(seasons) > 0 {
				out.Seasons = seasons
			}
		}
	}

	sourceRaw, hasSource := extractBalanced(html, "source:", '{', '}')
	if hasSource {
		if m := reHLSInline.FindStringSubmatch(sourceRaw); m != nil && reHTTP.MatchString(m[1]) {
			out.MovieHLS = m[1]
		}
		if m := reDashInline.FindStringSubmatch(sourceRaw); m != nil && reHTTP.MatchString(m[1]) {
			out.MovieDash = m[1]
		} else if m := reDashaInline.FindStringSubmatch(sourceRaw); m != nil && reHTTP.MatchString(m[1]) {
			out.MovieDash = m[1]
		}
	}
	if out.MovieHLS == "" {
		if m := reHLSFull.FindStringSubmatch(html); m != nil {
			out.MovieHLS = m[1]
		}
	}
	if out.MovieDash == "" {
		if m := reDashFull.FindStringSubmatch(html); m != nil {
			out.MovieDash = m[1]
		}
	}

	audioRaw := ""
	if hasSource {
		if raw, ok := extractBalanced(sourceRaw, "audio:", '{', '}'); ok {
			audioRaw = raw
		}
	}
	if audioRaw == "" {
		if raw, ok := extractBalanced(html, "audio:", '{', '}'); ok {
			audioRaw = raw
		}
	}
	if audioRaw != "" {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(audioRaw), &parsed); err == nil && parsed != nil {
			if _, ok := parsed["names"].([]any); ok {
				out.MovieAudio = parsed
			}
		}
	}
	return out
}

func jsStringValue(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return jsValueToString(v)
}

func findEmbedURL(html, pageURL string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return ""
	}
	found := ""
	doc.Find("iframe[src]").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		src, _ := s.Attr("src")
		abs, ok := absURL(src, pageURL)
		if !ok {
			return true
		}
		u, err := url.Parse(abs)
		if err != nil {
			return true
		}
		if strings.Contains(u.Path, "/embed/") {
			found = abs
			return false
		}
		return true
	})
	return found
}

func datedBase(offsetDays int, tz *time.Location) string {
	now := time.Now().In(tz).Add(time.Duration(offsetDays) * 24 * time.Hour)
	day := now.Format("2")
	month := strings.ToLower(now.Format("Jan"))
	return fmt.Sprintf("https://%s%s.zet-flix.online/", day, month)
}

func (z *Zetflix) candidateBases() []string {
	list := []string{
		z.activeBase(),
		"https://zetflix.run/",
		datedBase(0, z.cfg.Timezone),
		datedBase(-1, z.cfg.Timezone),
		datedBase(1, z.cfg.Timezone),
		datedBase(-2, z.cfg.Timezone),
		datedBase(2, z.cfg.Timezone),
		datedBase(3, z.cfg.Timezone),
		"https://zetflix.online/",
		"https://zet-flix.online/",
		"https://go.zet-flix.online/",
		"https://www.zetflix-hd.run/",
	}
	seen := map[string]bool{}
	out := []string{}
	for _, b := range list {
		if b == "" {
			continue
		}
		if !strings.HasSuffix(b, "/") {
			b += "/"
		}
		key := strings.ToLower(b)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, b)
	}
	return out
}

func looksLike404(html string) bool {
	if len(html) < 200 {
		return true
	}
	return re404.MatchString(html)
}

func (z *Zetflix) fetchPage(ctx context.Context, relPath, referer string, ttl time.Duration) (*Page, error) {
	if ctx == nil {
		return nil, fmt.Errorf("nil context")
	}
	rel := "/" + strings.TrimLeft(relPath, "/")
	if rel == "/" {
		rel = "/"
	}
	cacheKey := "page:" + rel
	if cached, ok := z.pages.Get(cacheKey); ok {
		return &cached, nil
	}
	var lastErr error
	for _, base := range z.candidateBases() {
		baseURL, err := url.Parse(base)
		if err != nil {
			continue
		}
		u := baseURL.ResolveReference(&url.URL{Path: strings.TrimLeft(rel, "/")})
		ref := referer
		if ref == "" {
			ref = base
		}
		res, err := doFetch(ctx, z.client, http.MethodGet, u.String(), map[string]string{
			"referer":         ref,
			"accept-language": "ru,en;q=0.8",
		}, "", 18*time.Second)
		if err != nil {
			lastErr = err
			continue
		}
		if res.Status == 404 {
			continue
		}
		if res.Status < 200 || res.Status >= 300 {
			lastErr = fmt.Errorf("HTTP %d for %s", res.Status, u.String())
			continue
		}
		html := string(res.Body)
		if looksLike404(html) {
			continue
		}
		z.setActiveBase(base)
		page := Page{URL: res.FinalURL, HTML: html, Base: base}
		if page.URL == "" {
			page.URL = u.String()
		}
		z.pages.Set(cacheKey, page, ttl)
		return &page, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("Could not fetch %s from any Zetflix mirror", rel)
}

func (z *Zetflix) fetchEmbed(ctx context.Context, iframeURL, referrer string) (string, error) {
	if ctx == nil {
		return "", fmt.Errorf("nil context")
	}
	cacheKey := "embed:" + iframeURL
	if cached, ok := z.embeds.Get(cacheKey); ok {
		return cached, nil
	}
	candidates := []string{iframeURL}
	if u, err := url.Parse(iframeURL); err == nil && strings.Contains(u.Path, "/embed/") {
		for _, host := range []string{"api.datavex.ws", "api.ortified.ws", "api.corevia.ws", "api.nextembed.ws"} {
			if u.Hostname() != host {
				alt := *u
				if p := u.Port(); p != "" {
					alt.Host = host + ":" + p
				} else {
					alt.Host = host
				}
				candidates = append(candidates, alt.String())
			}
		}
	}
	var lastErr error
	for _, embedURL := range candidates {
		ref := referrer
		if ref == "" {
			if u, err := url.Parse(embedURL); err == nil {
				ref = u.Scheme + "://" + u.Host + "/"
			}
		}
		res, err := doFetch(ctx, z.client, http.MethodGet, embedURL, map[string]string{
			"referer": ref,
			"accept":  "*/*",
		}, "", 20*time.Second)
		if err != nil {
			lastErr = err
			continue
		}
		if res.Status < 200 || res.Status >= 300 {
			lastErr = fmt.Errorf("HTTP %d for embed %s", res.Status, embedURL)
			continue
		}
		html := string(res.Body)
		if len(html) < 500 {
			lastErr = fmt.Errorf("Empty embed page %s", embedURL)
			continue
		}
		z.embeds.Set(cacheKey, html, embedTTL)
		return html, nil
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", fmt.Errorf("Could not fetch player embed")
}

func (z *Zetflix) searchZetflix(ctx context.Context, query string) []Meta {
	q := cleanupText(query)
	if q == "" {
		return nil
	}
	cacheKey := "search:" + strings.ToLower(q)
	if cached, ok := z.searches.Get(cacheKey); ok {
		return cached
	}
	var lastErr error
	for _, base := range z.candidateBases() {
		baseURL, err := url.Parse(base)
		if err != nil {
			continue
		}
		u := baseURL.ResolveReference(&url.URL{Path: "index.php"})
		form := url.Values{}
		form.Set("do", "search")
		form.Set("subaction", "search")
		form.Set("story", q)
		res, err := doFetch(ctx, z.client, http.MethodPost, u.String(), map[string]string{
			"content-type":    "application/x-www-form-urlencoded",
			"referer":         base,
			"accept-language": "ru,en;q=0.8",
		}, form.Encode(), 20*time.Second)
		if err != nil {
			lastErr = err
			continue
		}
		if res.Status < 200 || res.Status >= 300 {
			lastErr = fmt.Errorf("HTTP %d for search on %s", res.Status, base)
			continue
		}
		html := string(res.Body)
		if looksLike404(html) {
			continue
		}
		z.setActiveBase(base)
		pageURL := res.FinalURL
		if pageURL == "" {
			pageURL = u.String()
		}
		items := parseCards(html, pageURL, "")
		z.searches.Set(cacheKey, items, embedTTL)
		return items
	}
	if lastErr != nil {
		logWarn("[zetflix] search failed: %v", lastErr)
	}
	return nil
}

func (z *Zetflix) getCatalog(ctx context.Context, kind, search string, skip int) ([]Meta, error) {
	if kind != "series" {
		kind = "movie"
	}
	if search != "" {
		all := z.searchZetflix(ctx, search)
		out := []Meta{}
		for _, item := range all {
			if item.Type == kind {
				out = append(out, item)
			}
		}
		return out, nil
	}
	const perPage = 12
	page := skip / perPage
	if page < 0 {
		page = 0
	}
	page++
	listPath := "/filmy/"
	if kind == "series" {
		listPath = "/serialis/"
	}
	relPath := listPath
	if page > 1 {
		relPath = strings.TrimSuffix(listPath, "/") + "/page/" + strconv.Itoa(page) + "/"
	}
	pageData, err := z.fetchPage(ctx, relPath, "", pageTTL)
	if err != nil {
		return nil, err
	}
	return parseCards(pageData.HTML, pageData.URL, kind), nil
}

func (z *Zetflix) getMeta(ctx context.Context, kind, id string) (*MetaDetail, error) {
	parsed := decodeID(id)
	if parsed == nil {
		return nil, nil
	}
	if kind != "series" {
		kind = "movie"
	}
	detail, err := z.fetchPage(ctx, parsed.Path, "", pageTTL)
	if err != nil {
		return nil, err
	}
	info := parseDetail(detail.HTML, detail.URL, kind)
	meta := &MetaDetail{
		ID:          parsed.BaseID,
		Type:        kind,
		Name:        info.Title,
		Poster:      info.Poster,
		Background:  info.Poster,
		PosterShape: "poster",
		Description: info.Description,
		Year:        info.Year,
		Genres:      info.Genres,
	}
	if kind == "series" {
		if embedURL := findEmbedURL(detail.HTML, detail.URL); embedURL != "" {
			embedHTML, err := z.fetchEmbed(ctx, embedURL, detail.URL)
			if err != nil {
				logWarn("[zetflix] could not load episodes for meta: %v", err)
			} else {
				embed := parseEmbed(embedHTML)
				if len(embed.Seasons) > 0 {
					videos := []Video{}
					for _, s := range embed.Seasons {
						for _, e := range s.Episodes {
							title := e.Title
							if title == "" {
								title = fmt.Sprintf("Сезон %d · Серия %d", s.Season, e.Episode)
							}
							videos = append(videos, Video{
								ID:        fmt.Sprintf("%s:s%d:e%d", parsed.BaseID, s.Season, e.Episode),
								Title:     title,
								Season:    s.Season,
								Episode:   e.Episode,
								Thumbnail: info.Poster,
							})
						}
					}
					sort.SliceStable(videos, func(i, j int) bool {
						if videos[i].Season != videos[j].Season {
							return videos[i].Season < videos[j].Season
						}
						return videos[i].Episode < videos[j].Episode
					})
					if len(videos) > 0 {
						meta.Videos = videos
					}
				}
			}
		}
	}
	return meta, nil
}

func audioNamesFromInfo(info any) []string {
	m, ok := info.(map[string]any)
	if !ok || m == nil {
		return nil
	}
	raw, ok := m["names"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		} else if v == nil {
			out = append(out, "")
		} else {
			out = append(out, jsValueToString(v))
		}
	}
	return out
}

func preferredAudioIndex(cfg *Config, info any) int {
	if cfg.AudioIndex != nil {
		return *cfg.AudioIndex
	}
	names := audioNamesFromInfo(info)
	if len(names) == 0 {
		return 0
	}
	for i, n := range names {
		if reOriginalAudio.MatchString(n) {
			return i
		}
	}
	for i, n := range names {
		if reEnglishAudio.MatchString(n) {
			return i
		}
	}
	return 0
}

func normalizeTitle(value string) string {
	s := strings.ToLower(cleanupText(value))
	s = strings.ReplaceAll(s, "ё", "е")
	s = reNonTitle.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func (z *Zetflix) fetchCinemetaMeta(ctx context.Context, kind, imdbID string) (map[string]any, error) {
	cacheKey := "cinemeta:" + kind + ":" + imdbID
	if cached, ok := z.cinemeta.Get(cacheKey); ok {
		return cached, nil
	}
	res, err := doFetch(ctx, z.client, http.MethodGet,
		fmt.Sprintf("https://v3-cinemeta.strem.io/meta/%s/%s.json", kind, imdbID),
		nil, "", 15*time.Second)
	if err != nil {
		return nil, err
	}
	if res.Status < 200 || res.Status >= 300 {
		return nil, fmt.Errorf("Cinemeta HTTP %d", res.Status)
	}
	var payload map[string]any
	if err := json.Unmarshal(res.Body, &payload); err != nil {
		return nil, err
	}
	metaVal, ok := payload["meta"]
	if !ok || metaVal == nil {
		return nil, nil
	}
	meta, ok := metaVal.(map[string]any)
	if !ok {
		return nil, nil
	}
	z.cinemeta.Set(cacheKey, meta, 30*time.Minute)
	return meta, nil
}

func (z *Zetflix) findBestZetflixMatch(ctx context.Context, kind, title string, year *int) *Meta {
	variants := []string{}
	addVariant := func(q string) {
		v := cleanupText(q)
		if utf8.RuneCountInString(v) >= 2 {
			for _, existing := range variants {
				if existing == v {
					return
				}
			}
			variants = append(variants, v)
		}
	}
	addVariant(title)
	addVariant(reSplitTitle.ReplaceAllString(title, " "))
	parts := reSplitTitle.Split(title, -1)
	if len(parts) > 0 {
		addVariant(parts[0])
	}

	seen := map[string]bool{}
	all := []Meta{}
	for _, q := range variants {
		results := z.searchZetflix(ctx, q)
		for _, item := range results {
			if !seen[item.ID] {
				seen[item.ID] = true
				all = append(all, item)
			}
		}
		if len(all) > 0 {
			break
		}
	}
	if len(all) == 0 {
		return nil
	}
	nq := normalizeTitle(title)
	type scored struct {
		item  Meta
		score int
	}
	scoredItems := make([]scored, len(all))
	for idx, item := range all {
		ni := normalizeTitle(item.Name)
		score := 0
		if item.Type == kind {
			score += 100
		}
		if ni == nq {
			score += 200
		} else if strings.Contains(ni, nq) || strings.Contains(nq, ni) {
			score += 60
		}
		if year != nil && item.Year != nil {
			if *year == *item.Year {
				score += 30
			} else {
				score -= 15
			}
		}
		bonus := 20 - idx
		if bonus > 0 {
			score += bonus
		}
		scoredItems[idx] = scored{item: item, score: score}
	}
	sort.SliceStable(scoredItems, func(i, j int) bool { return scoredItems[i].score > scoredItems[j].score })
	return &scoredItems[0].item
}

func (z *Zetflix) getStreamsForImdb(ctx context.Context, kind string, parsed *VideoID, publicBase string) []Stream {
	cm, err := z.fetchCinemetaMeta(ctx, kind, parsed.IMDbID)
	if err != nil {
		logWarn("[zetflix] Cinemeta lookup failed: %v", err)
		return nil
	}
	if cm == nil {
		return nil
	}
	title := cleanupText(jsStringValue(cm["name"]))
	if title == "" {
		return nil
	}
	yearRaw := cm["year"]
	if !jsTruthy(yearRaw) {
		yearRaw = cm["releaseInfo"]
	}
	var year *int
	if m := reSearchYear.FindStringSubmatch(jsValueToString(yearRaw)); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			year = &n
		}
	}
	match := z.findBestZetflixMatch(ctx, kind, title, year)
	if match == nil {
		logInfo("[zetflix] no Zetflix match for %s (%s)", parsed.IMDbID, title)
		return nil
	}
	logInfo("[zetflix] %s (%s) -> %s (%s)", parsed.IMDbID, title, match.Name, match.ID)

	if kind == "movie" {
		return z.getStreams(ctx, "movie", match.ID, publicBase)
	}
	if parsed.Season == nil || parsed.Episode == nil {
		return nil
	}
	siteMeta, err := z.getMeta(ctx, "series", match.ID)
	if err != nil {
		logWarn("[zetflix] meta lookup for match failed: %v", err)
		return nil
	}
	if siteMeta == nil || len(siteMeta.Videos) == 0 {
		return nil
	}
	videos := append([]Video(nil), siteMeta.Videos...)
	sort.SliceStable(videos, func(i, j int) bool {
		if videos[i].Season != videos[j].Season {
			return videos[i].Season < videos[j].Season
		}
		return videos[i].Episode < videos[j].Episode
	})
	var chosen *Video
	for i := range videos {
		if videos[i].Season == *parsed.Season && videos[i].Episode == *parsed.Episode {
			chosen = &videos[i]
			break
		}
	}
	if chosen == nil {
		firstSeasonCount := 1
		if len(videos) > 0 {
			count := 0
			for _, v := range videos {
				if v.Season == videos[0].Season {
					count++
				}
			}
			if count > 0 {
				firstSeasonCount = count
			}
		}
		idx := (*parsed.Season-1)*firstSeasonCount + (*parsed.Episode - 1)
		if idx >= 0 && idx < len(videos) {
			chosen = &videos[idx]
		}
	}
	if chosen == nil {
		for i := range videos {
			if videos[i].Episode == *parsed.Episode {
				chosen = &videos[i]
				break
			}
		}
	}
	if chosen == nil {
		for i := range videos {
			if videos[i].Season == *parsed.Season {
				chosen = &videos[i]
				break
			}
		}
	}
	if chosen == nil {
		chosen = &videos[0]
	}
	return z.getStreams(ctx, "series", chosen.ID, publicBase)
}

func (z *Zetflix) getStreams(ctx context.Context, kind, id, publicBase string) []Stream {
	parsed := parseVideoID(id)
	if parsed == nil {
		return nil
	}
	if kind != "series" {
		kind = "movie"
	}
	if parsed.Source == "tt" {
		return z.getStreamsForImdb(ctx, kind, parsed, publicBase)
	}
	detail, err := z.fetchPage(ctx, parsed.Path, "", pageTTL)
	if err != nil {
		logWarn("[zetflix] detail failed for %s: %v", id, err)
		return nil
	}
	embedURL := findEmbedURL(detail.HTML, detail.URL)
	if embedURL == "" {
		logWarn("[zetflix] no player iframe found at %s", detail.URL)
		return nil
	}
	embedHTML, err := z.fetchEmbed(ctx, embedURL, detail.URL)
	if err != nil {
		logWarn("[zetflix] embed failed for %s: %v", id, err)
		return nil
	}
	embed := parseEmbed(embedHTML)

	var selected *Episode
	if parsed.Season != nil && parsed.Episode != nil {
		for si := range embed.Seasons {
			if embed.Seasons[si].Season == *parsed.Season {
				for ei := range embed.Seasons[si].Episodes {
					if embed.Seasons[si].Episodes[ei].Episode == *parsed.Episode {
						selected = &embed.Seasons[si].Episodes[ei]
						break
					}
				}
				if selected == nil && *parsed.Episode <= 0 && len(embed.Seasons[si].Episodes) > 0 {
					selected = &embed.Seasons[si].Episodes[0]
				}
				break
			}
		}
	}
	if selected == nil && len(embed.Seasons) > 0 && (parsed.Season == nil || parsed.Episode == nil) {
		if len(embed.Seasons[0].Episodes) > 0 {
			selected = &embed.Seasons[0].Episodes[0]
		}
	}

	streamURL, dashURL, label := "", "", ""
	var selectedAudio any
	if selected != nil {
		streamURL = selected.HLS
		dashURL = selected.Dash
		label = selected.Title
		selectedAudio = selected.Audio
	}
	if selected == nil && embed.MovieHLS != "" {
		streamURL = embed.MovieHLS
		if kind == "series" {
			label = "Первый доступный источник"
		} else {
			label = "Фильм"
		}
	}
	if dashURL == "" && embed.MovieDash != "" {
		dashURL = embed.MovieDash
	}
	if streamURL == "" && dashURL == "" {
		return nil
	}
	if label == "" {
		info := parseDetail(detail.HTML, detail.URL, kind)
		label = info.Title
		if label == "" {
			label = "Zetflix"
		}
	}

	base := strings.TrimSuffix(publicBase, "/")
	ffmpegReady := dashURL != "" && publicBase != "" && z.cfg.FFmpeg != ""
	audioInfo := selectedAudio
	if audioInfo == nil {
		if embed.MovieAudio != nil {
			audioInfo = embed.MovieAudio
		}
	}
	defaultAudio := preferredAudioIndex(z.cfg, audioInfo)
	audioNames := audioNamesFromInfo(audioInfo)

	if ffmpegReady {
		audiosParam := ""
		if len(audioNames) > 0 {
			if raw, err := json.Marshal(audioNames); err == nil {
				audiosParam = "&audios=" + b64urlEncode(raw)
			}
		}
		streamURLOut := fmt.Sprintf("%s/dash-hls?url=%s&audio=%d%s",
			base, encodeURIComponent(dashURL), defaultAudio, audiosParam)
		return []Stream{{
			Name:          "Zetflix",
			Title:         label + " · HQ",
			URL:           streamURLOut,
			BehaviorHints: &BehaviorHints{BingeGroup: "zetflix-dash"},
		}}
	}
	if streamURL != "" {
		finalURL := ""
		if publicBase != "" {
			finalURL = fmt.Sprintf("%s/hls?url=%s", base, encodeURIComponent(streamURL))
		} else if u, err := normalizeUpstreamURL(streamURL); err == nil {
			finalURL = u.String()
		}
		if finalURL != "" {
			return []Stream{{
				Name:          "Zetflix",
				Title:         label,
				URL:           finalURL,
				BehaviorHints: &BehaviorHints{BingeGroup: "zetflix"},
			}}
		}
	}
	return nil
}

func normalizeUpstreamURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	host := u.Hostname()
	if strings.HasSuffix(strings.ToLower(host), ".interkh.com") {
		newHost := host[:len(host)-len(".interkh.com")] + ".showvid.ws"
		if p := u.Port(); p != "" {
			u.Host = newHost + ":" + p
		} else {
			u.Host = newHost
		}
	}
	return u, nil
}
