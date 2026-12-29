package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var (
	reBaseURL        = regexp.MustCompile(`(?i)<BaseURL>\s*([^<]+?)\s*</BaseURL>`)
	reRepresentation = regexp.MustCompile(`<Representation\b([^>]*)>`)
	reRepBlock       = regexp.MustCompile(`<Representation\b([^>]*)>([\s\S]*?)</Representation>`)
	reSegmentTpl     = regexp.MustCompile(`<SegmentTemplate\b([^>]*)>`)
	reSegmentTL      = regexp.MustCompile(`<SegmentTimeline>([\s\S]*?)</SegmentTimeline>`)
	reS              = regexp.MustCompile(`<S\s+([^/>]*)`)
	reAttrT          = regexp.MustCompile(`t="([0-9]+)"`)
	reAttrD          = regexp.MustCompile(`d="([0-9]+)"`)
	reAttrR          = regexp.MustCompile(`r="([0-9]+)"`)
	reStartNumber    = regexp.MustCompile(`startNumber="([0-9]+)"`)
	reInitAttr       = regexp.MustCompile(`initialization="([^"]+)"`)
	reMediaAttr      = regexp.MustCompile(`media="([^"]+)"`)
	reRepIDAttr      = regexp.MustCompile(`\sid="([^"]+)"`)
	reInterkh        = regexp.MustCompile(`(?i)\.interkh\.com`)
	reSegLine        = regexp.MustCompile(`(?m)^(seg_[0-9]+\.(m4s|ts))[ \t\r]*$`)
	rePipeS          = regexp.MustCompile(`(?i)eng|english|англ`)
	rePipeU          = regexp.MustCompile(`(?i)укр|ukr|україн`)
	rePipeJ          = regexp.MustCompile(`(?i)jpn|japanese|япон`)
	rePipeK          = regexp.MustCompile(`(?i)kor|korean|корей`)
	rePipeR          = regexp.MustCompile(`(?i)оригинал|рус|russian|hdrezka|lostfilm|newstudio|tvshows|novafilm|rezka|дубл|дубляж`)
	reAllowedHost    = []string{".showvid.ws", ".interkh.com"}
	reMPDDuration    = regexp.MustCompile(`mediaPresentationDuration="([^"]+)"`)
	reISODuration    = regexp.MustCompile(`^PT(?:([0-9]+(?:\.[0-9]+)?)H)?(?:([0-9]+(?:\.[0-9]+)?)M)?(?:([0-9]+(?:\.[0-9]+)?)S)?$`)
)

const (
	segmentDuration = 4.004
	chunkSegments   = 5
	chunkDuration   = segmentDuration * chunkSegments
)

type DashMeta struct {
	Key          string   `json:"key"`
	Width        int      `json:"width"`
	Height       int      `json:"height"`
	Bandwidth    int64    `json:"bandwidth"`
	VCodec       string   `json:"vcodec"`
	VIndex       int      `json:"vindex"`
	Format       int      `json:"format"`
	AudioCount   int      `json:"audioCount"`
	AudioNames   []string `json:"audioNames"`
	DefaultAudio int      `json:"defaultAudio"`
	Duration     float64  `json:"duration,omitempty"`
	Chunked      bool     `json:"chunked,omitempty"`
	CreatedAt    int64    `json:"createdAt"`
}

type DashSession struct {
	Key         string
	Dir         string
	ctx         context.Context
	cancel      context.CancelFunc
	metaMu      sync.RWMutex
	meta        DashMeta
	stateMu     sync.Mutex
	status      string
	complete    bool
	ready       bool
	errMsg      string
	stderrTail  string
	running     bool
	aborted     bool
	pid         int
	startedAt   int64
	lastAccess  atomic.Int64
	lastSegMu   sync.Mutex
	lastSeg     map[string]int
	chunkMu     sync.Mutex
	chunks      map[int]*chunkState
	audioChunks map[int]map[int]*chunkState
	sourceVideo []string
	sourceAudio [][]string
}

type chunkState struct {
	status string
	err    string
}

func (s *DashSession) touch() {
	s.lastAccess.Store(nowMillis())
}

func (s *DashSession) getMeta() DashMeta {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	out := s.meta
	if s.meta.AudioNames != nil {
		out.AudioNames = append([]string(nil), s.meta.AudioNames...)
	}
	return out
}

func (s *DashSession) setAudio(names []string, defaultAudio int) {
	s.metaMu.Lock()
	s.meta.AudioNames = names
	s.meta.DefaultAudio = defaultAudio
	s.metaMu.Unlock()
}

func (s *DashSession) snapshot() (status string, complete, ready, running bool, errMsg string) {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.status, s.complete, s.ready, s.running, s.errMsg
}

func (s *DashSession) isAborted() bool {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	return s.aborted
}

func (s *DashSession) appendStderr(text string) {
	s.stateMu.Lock()
	s.stderrTail = lastRunes(s.stderrTail+text, 4000)
	s.stateMu.Unlock()
}

func (s *DashSession) markAborted() {
	s.stateMu.Lock()
	s.aborted = true
	pid := s.pid
	s.stateMu.Unlock()
	s.cancel()
	if pid > 0 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

type MpdVideo struct {
	Index     int
	Width     int
	Height    int
	Bandwidth int64
	Codecs    string
}

type DashManager struct {
	cfg          *Config
	client       *http.Client
	ctx          context.Context
	sessionsMu   sync.Mutex
	sessions     map[string]*DashSession
	startingMu   sync.Mutex
	startingLock map[string]*sync.Mutex
	sourceMu     sync.Mutex
	sourceLocks  map[string]*sync.Mutex
	videoSem     chan struct{}
}

func newDashManager(cfg *Config, client *http.Client, ctx context.Context) *DashManager {
	return &DashManager{
		cfg:          cfg,
		client:       client,
		ctx:          ctx,
		sessions:     map[string]*DashSession{},
		startingLock: map[string]*sync.Mutex{},
		sourceLocks:  map[string]*sync.Mutex{},
		videoSem:     make(chan struct{}, 2),
	}
}

func isAllowedProxyHost(hostname string) bool {
	h := strings.ToLower(hostname)
	for _, suffix := range reAllowedHost {
		if strings.HasSuffix(h, suffix) {
			return true
		}
	}
	return false
}

func dashSessionKey(dashURL string, cfg *Config) (string, error) {
	u, err := normalizeUpstreamURL(dashURL)
	if err != nil {
		return "", err
	}
	profile := "v5"
	if !(cfg.VideoCodec == "h264" && cfg.VideoBitrate == "8M") {
		profile = "v5-" + cfg.VideoCodec + "-" + cfg.VideoBitrate
	}
	hash := sha256Hex(strings.ToLower(u.Hostname()) + u.Path + "|" + profile)
	return hash[:16], nil
}

func sourceCacheKey(rawURL string) string {
	u, err := normalizeUpstreamURL(rawURL)
	if err != nil {
		return sha256Hex(rawURL)[:32]
	}
	return sha256Hex(strings.ToLower(u.Hostname()) + u.Path)[:32]
}

func parseMpdVideo(mpd string) *MpdVideo {
	var best *MpdVideo
	videoCount := 0
	for _, m := range reRepresentation.FindAllStringSubmatch(mpd, -1) {
		attrs := parseAttrs(m[1])
		mime := attrs["mimeType"]
		if !strings.HasPrefix(strings.ToLower(mime), "video/") {
			continue
		}
		idx := videoCount
		videoCount++
		width, _ := strconv.Atoi(attrs["width"])
		height, _ := strconv.Atoi(attrs["height"])
		bandwidth, _ := strconv.ParseInt(attrs["bandwidth"], 10, 64)
		codecs := attrs["codecs"]
		if best == nil || bandwidth > best.Bandwidth {
			best = &MpdVideo{Index: idx, Width: width, Height: height, Bandwidth: bandwidth, Codecs: codecs}
		}
	}
	return best
}

func parseMpdDuration(mpd string) float64 {
	m := reMPDDuration.FindStringSubmatch(mpd)
	if m == nil {
		return 0
	}
	iso := reISODuration.FindStringSubmatch(strings.TrimSpace(m[1]))
	if iso == nil {
		return 0
	}
	total := 0.0
	if iso[1] != "" {
		if v, err := strconv.ParseFloat(iso[1], 64); err == nil {
			total += v * 3600
		}
	}
	if iso[2] != "" {
		if v, err := strconv.ParseFloat(iso[2], 64); err == nil {
			total += v * 60
		}
	}
	if iso[3] != "" {
		if v, err := strconv.ParseFloat(iso[3], 64); err == nil {
			total += v
		}
	}
	return total
}

// syntheticPlaylist exposes the full known duration while chunk workers are
// still producing segments. Each chunk is chunkSegments full 4.004s segments
// (the periodic short segments of a single long HLS playlist do not occur when
// each chunk starts a fresh ffmpeg process).
func syntheticPlaylist(duration float64) string {
	if duration <= 0 {
		return ""
	}
	totalSegs := totalSegmentCount(duration)
	var b strings.Builder
	b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n")
	for i := 0; i < totalSegs; i++ {
		d := segmentDuration
		if i == totalSegs-1 {
			rem := duration - float64(i)*segmentDuration
			if rem > 0.001 {
				d = rem
			}
		}
		fmt.Fprintf(&b, "#EXTINF:%.3f,\nseg_%05d.ts\n", d, i)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

func totalSegmentCount(duration float64) int {
	if duration <= 0 {
		return 0
	}
	n := int(math.Ceil(duration / segmentDuration))
	if n < 1 {
		n = 1
	}
	return n
}

func totalChunkCount(duration float64) int {
	segs := totalSegmentCount(duration)
	return (segs + chunkSegments - 1) / chunkSegments
}

func (s *DashSession) claimChunk(k int) bool {
	s.chunkMu.Lock()
	defer s.chunkMu.Unlock()
	if s.chunks == nil {
		s.chunks = map[int]*chunkState{}
	}
	if _, ok := s.chunks[k]; ok {
		return false
	}
	s.chunks[k] = &chunkState{status: "running"}
	return true
}

func (s *DashSession) recordChunk(k int, errMsg string) (done, failed int) {
	s.chunkMu.Lock()
	defer s.chunkMu.Unlock()
	if s.chunks == nil {
		s.chunks = map[int]*chunkState{}
	}
	state := s.chunks[k]
	if state == nil {
		state = &chunkState{}
		s.chunks[k] = state
	}
	if errMsg == "" {
		state.status = "done"
	} else {
		state.status = "failed"
		state.err = errMsg
	}
	for _, st := range s.chunks {
		switch st.status {
		case "done":
			done++
		case "failed":
			failed++
		}
	}
	return done, failed
}

func waitForAudioSegment(ctx context.Context, sess *DashSession, audioIdx, k int, file string, timeout time.Duration) bool {
	if _, err := os.Stat(file); err == nil {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-sess.ctx.Done():
			return false
		case <-timer.C:
			return false
		case <-ticker.C:
			if _, err := os.Stat(file); err == nil {
				return true
			}
			if st, ok := sess.audioChunkStatus(audioIdx, k); ok && st == "failed" {
				return false
			}
		}
	}
}

func waitForSegment(ctx context.Context, sess *DashSession, file string, timeout time.Duration) bool {
	if _, err := os.Stat(file); err == nil {
		return true
	}
	if sess == nil {
		return false
	}
	status, _, _, running, _ := sess.snapshot()
	if !running || sess.isAborted() || (status != "starting" && status != "running") {
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-sess.ctx.Done():
			return false
		case <-timer.C:
			return false
		case <-ticker.C:
			if _, err := os.Stat(file); err == nil {
				return true
			}
			status, _, _, running, _ := sess.snapshot()
			if !running || sess.isAborted() || status == "failed" || status == "complete" {
				return false
			}
		}
	}
}

func guessAudioLang(name string) string {
	s := strings.ToLower(name)
	switch {
	case rePipeS.MatchString(s):
		return "eng"
	case rePipeU.MatchString(s):
		return "ukr"
	case rePipeJ.MatchString(s):
		return "jpn"
	case rePipeK.MatchString(s):
		return "kor"
	case rePipeR.MatchString(s):
		return "rus"
	}
	return ""
}

func mergeAudioNames(stored, requested []string, audioCount int) []string {
	out := make([]string, 0, audioCount)
	for i := 0; i < audioCount; i++ {
		name := ""
		if i < len(requested) {
			name = requested[i]
		} else if i < len(stored) {
			name = stored[i]
		}
		name = hlsAttr(name)
		if name == "" {
			name = fmt.Sprintf("Audio %d", i+1)
		}
		out = append(out, name)
	}
	return out
}

type mpdEntry struct {
	t int64
	d int64
}

type mpdRep struct {
	isVideo     bool
	isAudio     bool
	bandwidth   int64
	repID       string
	initRel     string
	mediaRel    string
	startNumber int64
	entries     []mpdEntry
}

func parsePrefetchTracks(mpd, mpdURL string) ([]string, [][]string) {
	baseRaw := ""
	if m := reBaseURL.FindStringSubmatch(mpd); m != nil {
		baseRaw = strings.TrimSpace(m[1])
	}
	parsedMPD, err := url.Parse(mpdURL)
	if err != nil {
		return nil, nil
	}
	resolved, err := parsedMPD.Parse(baseRaw)
	if err != nil {
		return nil, nil
	}
	norm, err := normalizeUpstreamURL(resolved.String())
	if err != nil {
		return nil, nil
	}
	base := norm.String()
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}

	reps := []mpdRep{}
	for _, m := range reRepBlock.FindAllStringSubmatch(mpd, -1) {
		attrs := parseAttrs(m[1])
		body := m[2]
		mime := attrs["mimeType"]
		isVideo := strings.HasPrefix(strings.ToLower(mime), "video/")
		isAudio := strings.HasPrefix(strings.ToLower(mime), "audio/")
		if !isVideo && !isAudio {
			continue
		}
		bandwidth, _ := strconv.ParseInt(attrs["bandwidth"], 10, 64)
		repID := attrs["id"]
		st := reSegmentTpl.FindStringSubmatch(body)
		if st == nil {
			continue
		}
		sa := parseAttrs(st[1])
		initRel := unescapeXML(sa["initialization"])
		mediaRel := unescapeXML(sa["media"])
		if mediaRel == "" {
			continue
		}
		startNumber := int64(1)
		if sm := reStartNumber.FindStringSubmatch(st[1]); sm != nil {
			if n, err := strconv.ParseInt(sm[1], 10, 64); err == nil {
				startNumber = n
			}
		}
		tl := reSegmentTL.FindStringSubmatch(body)
		if tl == nil {
			continue
		}
		entries := []mpdEntry{}
		var t int64
		for _, sm := range reS.FindAllStringSubmatch(tl[1], -1) {
			a := sm[1]
			if tm := reAttrT.FindStringSubmatch(a); tm != nil {
				n, _ := strconv.ParseInt(tm[1], 10, 64)
				t = n
			}
			dm := reAttrD.FindStringSubmatch(a)
			if dm == nil {
				continue
			}
			d, _ := strconv.ParseInt(dm[1], 10, 64)
			r := int64(0)
			if rm := reAttrR.FindStringSubmatch(a); rm != nil {
				n, _ := strconv.ParseInt(rm[1], 10, 64)
				r = n
			}
			for i := int64(0); i <= r; i++ {
				entries = append(entries, mpdEntry{t: t, d: d})
				t += d
			}
		}
		if len(entries) == 0 {
			continue
		}
		reps = append(reps, mpdRep{
			isVideo: isVideo, isAudio: isAudio, bandwidth: bandwidth, repID: repID,
			initRel: initRel, mediaRel: mediaRel, startNumber: startNumber, entries: entries,
		})
	}

	var bestVideo *mpdRep
	audioReps := []*mpdRep{}
	for i := range reps {
		r := &reps[i]
		if r.isVideo && (bestVideo == nil || r.bandwidth > bestVideo.bandwidth) {
			bestVideo = r
		}
		if r.isAudio {
			audioReps = append(audioReps, r)
		}
	}
	if bestVideo == nil {
		return nil, nil
	}

	build := func(rep *mpdRep) []string {
		fill := func(rel string, number, t int64) string {
			s := strings.ReplaceAll(rel, "$RepresentationID$", rep.repID)
			s = strings.ReplaceAll(s, "$Bandwidth$", strconv.FormatInt(rep.bandwidth, 10))
			s = strings.ReplaceAll(s, "$Number$", strconv.FormatInt(number, 10))
			s = strings.ReplaceAll(s, "$Time$", strconv.FormatInt(t, 10))
			return s
		}
		urls := []string{}
		if rep.initRel != "" {
			urls = append(urls, base+fill(rep.initRel, rep.startNumber, rep.entries[0].t))
		}
		for i, e := range rep.entries {
			urls = append(urls, base+fill(rep.mediaRel, rep.startNumber+int64(i), e.t))
		}
		return urls
	}

	videoURLs := build(bestVideo)
	audioLists := make([][]string, 0, len(audioReps))
	for _, r := range audioReps {
		audioLists = append(audioLists, build(r))
	}
	return videoURLs, audioLists
}

func interleaveURLs(videoURLs []string, audioLists [][]string) []string {
	maxLen := len(videoURLs)
	for _, a := range audioLists {
		if len(a) > maxLen {
			maxLen = len(a)
		}
	}
	out := []string{}
	for i := 0; i < maxLen; i++ {
		if i < len(videoURLs) {
			out = append(out, videoURLs[i])
		}
		for _, a := range audioLists {
			if i < len(a) {
				out = append(out, a[i])
			}
		}
	}
	return out
}

func parsePrefetchURLs(mpd, mpdURL string) ([]string, int) {
	videoURLs, audioLists := parsePrefetchTracks(mpd, mpdURL)
	return interleaveURLs(videoURLs, audioLists), len(audioLists)
}

func rewriteMPD(mpd, mpdURL, localBase, key string) (string, int) {
	text := reInterkh.ReplaceAllString(mpd, ".showvid.ws")
	parsedMPD, _ := url.Parse(mpdURL)
	replaced := 0
	text = reBaseURL.ReplaceAllStringFunc(text, func(match string) string {
		m := reBaseURL.FindStringSubmatch(match)
		if m == nil || parsedMPD == nil {
			return match
		}
		raw := strings.TrimSpace(m[1])
		resolved, err := parsedMPD.Parse(raw)
		if err != nil {
			return match
		}
		norm, err := normalizeUpstreamURL(resolved.String())
		if err != nil {
			return match
		}
		base := norm.String()
		if !strings.HasSuffix(base, "/") {
			base += "/"
		}
		replaced++
		return fmt.Sprintf("<BaseURL>%s/dashbase/%s/%s/</BaseURL>", localBase, key, b64urlEncode([]byte(base)))
	})
	return text, replaced
}

func (m *DashManager) pruneCache(keepKey string) {
	entries, err := os.ReadDir(m.cfg.CacheRoot)
	if err != nil {
		return
	}
	type dirInfo struct {
		name  string
		path  string
		mtime time.Time
	}
	dirs := []dirInfo{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(m.cfg.CacheRoot, e.Name())
		info, err := e.Info()
		mt := time.Time{}
		if err == nil {
			mt = info.ModTime()
		}
		dirs = append(dirs, dirInfo{name: e.Name(), path: p, mtime: mt})
	}
	slices.SortFunc(dirs, func(a, b dirInfo) int { return a.mtime.Compare(b.mtime) })
	count := len(dirs)
	for _, d := range dirs {
		if count <= m.cfg.MaxSessions {
			break
		}
		if d.name == keepKey {
			continue
		}
		m.sessionsMu.Lock()
		sess := m.sessions[d.name]
		running := false
		if sess != nil {
			_, _, _, running, _ = sess.snapshot()
		}
		if running {
			m.sessionsMu.Unlock()
			continue
		}
		if sess != nil {
			delete(m.sessions, d.name)
		}
		m.sessionsMu.Unlock()
		if err := os.RemoveAll(d.path); err == nil {
			count--
		}
	}
}

func (m *DashManager) initCache() {
	_ = os.MkdirAll(m.cfg.CacheRoot, 0755)
	entries, err := os.ReadDir(m.cfg.CacheRoot)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(m.cfg.CacheRoot, e.Name())
		complete := false
		metaPath := filepath.Join(dir, "session.json")
		idxPath := filepath.Join(dir, "stream_0", "index.m3u8")
		if raw, err := os.ReadFile(metaPath); err == nil {
			var meta DashMeta
			if json.Unmarshal(raw, &meta) == nil && meta.Format == 5 {
				if meta.Chunked {
					if _, err := os.Stat(filepath.Join(dir, "complete")); err == nil {
						complete = true
					}
				} else if idx, err := os.ReadFile(idxPath); err == nil && strings.Contains(string(idx), "#EXT-X-ENDLIST") {
					complete = true
				}
			}
		}
		if !complete {
			_ = os.RemoveAll(dir)
		}
	}
	m.pruneCache("")
}

func (m *DashManager) sessionDir(key string) string {
	return filepath.Join(m.cfg.CacheRoot, key)
}

func (m *DashManager) sourceFile(key, targetURL string) string {
	return filepath.Join(m.sessionDir(key), "src", sourceCacheKey(targetURL))
}

func (m *DashManager) fileLock(file string) *sync.Mutex {
	m.sourceMu.Lock()
	defer m.sourceMu.Unlock()
	l := m.sourceLocks[file]
	if l == nil {
		l = &sync.Mutex{}
		m.sourceLocks[file] = l
	}
	return l
}

func (m *DashManager) fetchSourceToCache(ctx context.Context, key, targetURL string) (string, error) {
	if ctx == nil {
		return "", fmt.Errorf("nil context")
	}
	norm, err := normalizeUpstreamURL(targetURL)
	if err != nil {
		return "", err
	}
	file := m.sourceFile(key, norm.String())
	if st, err := os.Stat(file); err == nil && st.Size() > 0 {
		return file, nil
	}
	lock := m.fileLock(file)
	lock.Lock()
	defer lock.Unlock()
	if st, err := os.Stat(file); err == nil && st.Size() > 0 {
		return file, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	res, err := doFetch(ctx, m.client, http.MethodGet, norm.String(), map[string]string{
		"referer": "https://zetflix.run/",
		"accept":  "*/*",
	}, "", 30*time.Second)
	if err != nil {
		return "", err
	}
	if res.Status < 200 || res.Status >= 300 {
		return "", fmt.Errorf("source HTTP %d", res.Status)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		return "", err
	}
	tmp := fmt.Sprintf("%s.%d.%d.tmp", file, os.Getpid(), nowMillis())
	if err := os.WriteFile(tmp, res.Body, 0644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, file); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return file, nil
}

func (m *DashManager) startSourcePrefetch(sess *DashSession, urls []string) {
	if len(urls) == 0 || m.cfg.PrefetchWorkers <= 0 {
		return
	}
	total := int64(len(urls))
	var next atomic.Int64
	var done atomic.Int64
	workers := m.cfg.PrefetchWorkers
	if workers > len(urls) {
		workers = len(urls)
	}
	for w := 0; w < workers; w++ {
		go func() {
			for {
				if sess.isAborted() || sess.ctx.Err() != nil {
					return
				}
				status, _, _, _, _ := sess.snapshot()
				if status == "failed" || status == "complete" {
					return
				}
				i := next.Add(1) - 1
				if i >= total {
					return
				}
				_, _ = m.fetchSourceToCache(sess.ctx, sess.Key, urls[i])
				if done.Add(1) == total {
					logInfo("[dash] %s source prefetched (%d files)", sess.Key, total)
				}
			}
		}()
	}
}

var (
	audioEncoderOnce sync.Once
	audioEncoderVal  string
)

func detectAudioEncoder(ctx context.Context, ffmpeg string) string {
	audioEncoderOnce.Do(func() {
		audioEncoderVal = "aac"
		if ffmpeg == "" {
			return
		}
		probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(probeCtx, ffmpeg, "-hide_banner", "-encoders").Output()
		if err == nil && regexp.MustCompile(`\baac_at\b`).Match(out) {
			audioEncoderVal = "aac_at"
		}
	})
	return audioEncoderVal
}

func (s *DashSession) claimAudioChunk(audioIdx, k int) bool {
	s.chunkMu.Lock()
	defer s.chunkMu.Unlock()
	if s.audioChunks == nil {
		s.audioChunks = map[int]map[int]*chunkState{}
	}
	m := s.audioChunks[audioIdx]
	if m == nil {
		m = map[int]*chunkState{}
		s.audioChunks[audioIdx] = m
	}
	if _, ok := m[k]; ok {
		return false
	}
	m[k] = &chunkState{status: "running"}
	return true
}

func (s *DashSession) recordAudioChunk(audioIdx, k int, errMsg string) {
	s.chunkMu.Lock()
	defer s.chunkMu.Unlock()
	if s.audioChunks == nil {
		s.audioChunks = map[int]map[int]*chunkState{}
	}
	m := s.audioChunks[audioIdx]
	if m == nil {
		m = map[int]*chunkState{}
		s.audioChunks[audioIdx] = m
	}
	st := m[k]
	if st == nil {
		st = &chunkState{}
		m[k] = st
	}
	if errMsg == "" {
		st.status = "done"
	} else {
		st.status = "failed"
		st.err = errMsg
	}
}

func (s *DashSession) audioChunkStatus(audioIdx, k int) (string, bool) {
	s.chunkMu.Lock()
	defer s.chunkMu.Unlock()
	m := s.audioChunks[audioIdx]
	if m == nil {
		return "", false
	}
	st := m[k]
	if st == nil {
		return "", false
	}
	return st.status, true
}

func (m *DashManager) waitForReady(ctx context.Context, sess *DashSession) error {
	deadline := time.NewTimer(45 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	meta := sess.getMeta()
	streamCount := meta.AudioCount + 1
	if streamCount < 1 {
		streamCount = 1
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-sess.ctx.Done():
			return sess.ctx.Err()
		case <-deadline.C:
			sess.stateMu.Lock()
			tail := ""
			if sess.stderrTail != "" {
				tail = ": " + lastRunes(sess.stderrTail, 300)
			}
			msg := "timed out waiting for first segments" + tail
			if sess.status != "failed" {
				sess.status = "failed"
				sess.errMsg = msg
			}
			sess.stateMu.Unlock()
			sess.markAborted()
			return errors.New(msg)
		case <-ticker.C:
			status, _, _, _, errMsg := sess.snapshot()
			if sess.isAborted() {
				return errors.New("session aborted")
			}
			if status == "failed" {
				if errMsg == "" {
					errMsg = "ffmpeg failed"
				}
				return errors.New(errMsg)
			}
			if status == "complete" {
				return nil
			}
			allReady := true
			if meta.Chunked {
				needed := []int{0}
				if meta.AudioCount > 0 {
					needed = append(needed, meta.DefaultAudio+1)
				}
				for _, streamIdx := range needed {
					p := filepath.Join(sess.Dir, "chunks", "0", fmt.Sprintf("stream_%d", streamIdx), "seg_00000.ts")
					if st, err := os.Stat(p); err != nil || st.Size() == 0 {
						allReady = false
						break
					}
				}
			} else {
				for i := 0; i < streamCount; i++ {
					idxPath := filepath.Join(sess.Dir, fmt.Sprintf("stream_%d", i), "index.m3u8")
					txt, err := os.ReadFile(idxPath)
					if err != nil || !strings.Contains(string(txt), "#EXTINF") {
						allReady = false
						break
					}
					mseg := reSegLine.FindStringSubmatch(string(txt))
					if mseg == nil {
						allReady = false
						break
					}
					if _, err := os.Stat(filepath.Join(sess.Dir, fmt.Sprintf("stream_%d", i), mseg[1])); err != nil {
						allReady = false
						break
					}
				}
			}
			if allReady {
				sess.stateMu.Lock()
				sess.ready = true
				if sess.status == "starting" {
					sess.status = "running"
				}
				sess.stateMu.Unlock()
				return nil
			}
		}
	}
}

func (m *DashManager) loadCompleted(key, dir string) *DashSession {
	idxPath := filepath.Join(dir, "stream_0", "index.m3u8")
	metaPath := filepath.Join(dir, "session.json")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return nil
	}
	var meta DashMeta
	if err := json.Unmarshal(raw, &meta); err != nil || meta.Format != 5 {
		return nil
	}
	if meta.Chunked {
		if _, err := os.Stat(filepath.Join(dir, "complete")); err != nil {
			return nil
		}
	} else {
		idx, err := os.ReadFile(idxPath)
		if err != nil || !strings.Contains(string(idx), "#EXT-X-ENDLIST") {
			return nil
		}
	}
	ctx, cancel := context.WithCancel(m.ctx)
	now := nowMillis()
	started := meta.CreatedAt
	if started == 0 {
		started = now
	}
	sess := &DashSession{
		Key: key, Dir: dir, ctx: ctx, cancel: cancel, meta: meta,
		status: "complete", complete: true, ready: true, startedAt: started,
	}
	sess.lastAccess.Store(now)
	return sess
}

func (m *DashManager) startSession(ctx context.Context, key, dir, dashURL string, requestedAudio int, requestedNames []string) (*DashSession, error) {
	upstream, err := normalizeUpstreamURL(dashURL)
	if err != nil {
		return nil, errors.New("bad dash url")
	}
	if !isAllowedProxyHost(upstream.Hostname()) {
		return nil, errors.New("dash host not allowed")
	}
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	m.pruneCache(key)

	mpdCtx, mpdCancel := context.WithTimeout(m.ctx, 20*time.Second)
	res, err := doFetch(mpdCtx, m.client, http.MethodGet, upstream.String(), map[string]string{
		"referer": "https://zetflix.run/",
		"accept":  "*/*",
	}, "", 20*time.Second)
	mpdCancel()
	if err != nil {
		return nil, err
	}
	if res.Status < 200 || res.Status >= 300 {
		return nil, fmt.Errorf("MPD HTTP %d", res.Status)
	}
	mpdText := string(res.Body)

	best := parseMpdVideo(mpdText)
	if best == nil {
		return nil, errors.New("no video track in DASH manifest")
	}
	videoURLs, audioLists := parsePrefetchTracks(mpdText, upstream.String())
	audioCount := len(audioLists)
	defaultAudio := 0
	if audioCount > 0 && requestedAudio >= 0 && requestedAudio < audioCount {
		defaultAudio = requestedAudio
	}
	audioNames := mergeAudioNames(nil, requestedNames, audioCount)
	duration := parseMpdDuration(mpdText)
	var prefetchURLs []string
	if duration > 0 {
		if audioCount > 0 {
			prefetchURLs = interleaveURLs(videoURLs, [][]string{audioLists[defaultAudio]})
		} else {
			prefetchURLs = interleaveURLs(videoURLs, nil)
		}
	} else {
		prefetchURLs = interleaveURLs(videoURLs, audioLists)
	}

	localBase := fmt.Sprintf("http://127.0.0.1:%d", m.cfg.Port)
	rewritten, replaced := rewriteMPD(mpdText, upstream.String(), localBase, key)
	if replaced == 0 {
		return nil, errors.New("DASH manifest has no BaseURL")
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.mpd"), []byte(rewritten), 0644); err != nil {
		return nil, err
	}
	meta := DashMeta{
		Key:          key,
		Width:        best.Width,
		Height:       best.Height,
		Bandwidth:    best.Bandwidth,
		VCodec:       m.cfg.VideoVCodecString,
		VIndex:       best.Index,
		Format:       5,
		AudioCount:   audioCount,
		AudioNames:   audioNames,
		DefaultAudio: defaultAudio,
		Duration:     duration,
		Chunked:      duration > 0,
		CreatedAt:    nowMillis(),
	}
	if meta.Bandwidth == 0 {
		meta.Bandwidth = 7000000
	}
	metaRaw, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "session.json"), metaRaw, 0644); err != nil {
		return nil, err
	}
	for i := range audioCount + 1 {
		if err := os.MkdirAll(filepath.Join(dir, fmt.Sprintf("stream_%d", i)), 0755); err != nil {
			return nil, err
		}
	}
	if m.cfg.FFmpeg == "" {
		return nil, errors.New("ffmpeg not found (set ZF_FFMPEG)")
	}
	if meta.Chunked {
		return m.startChunkedSession(ctx, key, dir, meta, prefetchURLs, videoURLs, audioLists)
	}

	sessionCtx, sessionCancel := context.WithCancel(m.ctx)
	audioEncoder := detectAudioEncoder(m.ctx, m.cfg.FFmpeg)
	args := []string{
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "file,http,https,tcp,tls,crypto,data",
		"-i", filepath.Join(dir, "manifest.mpd"),
		"-map", fmt.Sprintf("0:v:%d", best.Index),
	}
	varParts := []string{"v:0"}
	if audioCount > 0 {
		varParts[0] = "v:0,agroup:aud"
	}
	for i := 0; i < audioCount; i++ {
		args = append(args, "-map", fmt.Sprintf("0:a:%d", i))
		part := fmt.Sprintf("a:%d,agroup:aud", i)
		if lang := guessAudioLang(audioNames[i]); lang != "" {
			part += ",language:" + lang
		}
		if i == defaultAudio {
			part += ",default:yes"
		}
		varParts = append(varParts, part)
	}
	args = append(args,
		"-c:v", m.cfg.VideoEncoder,
		"-tag:v", m.cfg.VideoVCodecTag,
		"-b:v", m.cfg.VideoBitrate,
		"-maxrate", m.cfg.VideoMaxrate,
		"-bufsize", m.cfg.VideoBufsize,
	)
	if audioCount > 0 {
		args = append(args, "-c:a", audioEncoder, "-b:a", "192k", "-ac", "2")
	}
	args = append(args,
		"-f", "hls",
		"-hls_time", "4",
		"-hls_playlist_type", "event",
		"-hls_segment_filename", filepath.Join(dir, "stream_%v", "seg_%05d.ts"),
		"-master_pl_name", "master.m3u8",
		"-var_stream_map", strings.Join(varParts, " "),
		filepath.Join(dir, "stream_%v", "index.m3u8"),
	)

	cmd := exec.CommandContext(sessionCtx, m.cfg.FFmpeg, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		sessionCancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		sessionCancel()
		return nil, err
	}

	sess := &DashSession{
		Key: key, Dir: dir, ctx: sessionCtx, cancel: sessionCancel, meta: meta,
		status: "starting", running: true, pid: cmd.Process.Pid, startedAt: nowMillis(),
	}
	sess.lastAccess.Store(nowMillis())
	m.sessionsMu.Lock()
	m.sessions[key] = sess
	m.sessionsMu.Unlock()
	m.startSourcePrefetch(sess, prefetchURLs)

	go func() {
		logFile, logErr := os.OpenFile(filepath.Join(dir, "ffmpeg.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
		var writer io.Writer = io.Discard
		if logErr == nil {
			writer = logFile
		}
		tailWriter := &sessionTailWriter{sess: sess}
		_, _ = io.Copy(io.MultiWriter(writer, tailWriter), bufio.NewReader(stderrPipe))
		waitErr := cmd.Wait()
		if logErr == nil {
			_ = logFile.Close()
		}
		if sess.isAborted() {
			return
		}
		if waitErr == nil {
			sess.stateMu.Lock()
			sess.complete = true
			sess.ready = true
			sess.status = "complete"
			sess.running = false
			sess.pid = 0
			sess.stateMu.Unlock()
			_ = os.RemoveAll(filepath.Join(sess.Dir, "src"))
			logInfo("[dash] %s complete", key)
			return
		}
		sess.stateMu.Lock()
		alreadyFailed := sess.status == "failed"
		tail := lastRunes(sess.stderrTail, 300)
		if !alreadyFailed {
			sess.status = "failed"
			sess.errMsg = fmt.Sprintf("ffmpeg exited %v: %s", waitErr, tail)
		}
		sess.running = false
		sess.pid = 0
		errMsg := sess.errMsg
		sess.stateMu.Unlock()
		if !alreadyFailed {
			logWarn("[dash] %s failed: %s", key, errMsg)
		}
	}()

	if err := m.waitForReady(ctx, sess); err != nil {
		return nil, err
	}
	logInfo("[dash] %s started (%dx%d, %s, %d audio tracks, default %d)",
		key, meta.Width, meta.Height, meta.VCodec, audioCount, defaultAudio)
	return sess, nil
}

func (m *DashManager) startChunkedSession(ctx context.Context, key, dir string, meta DashMeta, prefetchURLs, videoURLs []string, audioLists [][]string) (*DashSession, error) {
	sessionCtx, sessionCancel := context.WithCancel(m.ctx)
	sess := &DashSession{
		Key: key, Dir: dir, ctx: sessionCtx, cancel: sessionCancel, meta: meta,
		status: "starting", running: true, startedAt: nowMillis(),
		chunks: map[int]*chunkState{}, audioChunks: map[int]map[int]*chunkState{},
		sourceVideo: videoURLs, sourceAudio: audioLists,
	}
	sess.lastAccess.Store(nowMillis())
	m.sessionsMu.Lock()
	m.sessions[key] = sess
	m.sessionsMu.Unlock()
	m.startSourcePrefetch(sess, prefetchURLs)

	totalChunks := totalChunkCount(meta.Duration)
	m.ensureChunk(sess, 0, totalChunks)
	if err := m.waitForReady(ctx, sess); err != nil {
		return nil, err
	}
	logInfo("[dash] %s started (%dx%d, %s, %d audio tracks, default %d, %d chunks, %d workers)",
		key, meta.Width, meta.Height, meta.VCodec, meta.AudioCount, meta.DefaultAudio,
		totalChunks, max(1, m.cfg.ChunkWorkers))
	go m.scheduleChunks(sess, totalChunks)
	return sess, nil
}

func (m *DashManager) ensureChunk(sess *DashSession, k, totalChunks int) {
	if sess == nil || k < 0 || k >= totalChunks || sess.isAborted() {
		return
	}
	status, _, _, _, _ := sess.snapshot()
	if status == "complete" || status == "failed" {
		return
	}
	if !sess.claimChunk(k) {
		return
	}
	go m.executeChunk(sess, k, totalChunks)
}

func (m *DashManager) scheduleChunks(sess *DashSession, totalChunks int) {
	workers := m.cfg.ChunkWorkers
	if workers < 1 {
		workers = 1
	}
	for w := 0; w < workers; w++ {
		go func() {
			for {
				if sess.ctx.Err() != nil || sess.isAborted() {
					return
				}
				status, _, _, _, _ := sess.snapshot()
				if status == "complete" || status == "failed" {
					return
				}
				next := -1
				for k := 0; k < totalChunks; k++ {
					if sess.claimChunk(k) {
						next = k
						break
					}
				}
				if next < 0 {
					return
				}
				m.executeChunk(sess, next, totalChunks)
			}
		}()
	}
}

func (m *DashManager) ensureAudioChunk(sess *DashSession, audioIdx, k, totalChunks int) {
	if sess == nil || audioIdx < 0 || k < 0 || k >= totalChunks || sess.isAborted() {
		return
	}
	meta := sess.getMeta()
	if audioIdx == meta.DefaultAudio {
		m.ensureChunk(sess, k, totalChunks)
		return
	}
	if sess.ctx.Err() != nil {
		return
	}
	if !sess.claimAudioChunk(audioIdx, k) {
		return
	}
	go m.executeAudioChunk(sess, audioIdx, k, totalChunks)
}

func (m *DashManager) prefetchChunkSource(sess *DashSession, k int, meta DashMeta, audioIdx int, includeVideo bool) {
	if k <= 0 || meta.Duration <= 0 || sess.ctx.Err() != nil {
		return
	}
	f0 := float64(k) * chunkDuration / meta.Duration
	f1 := (float64(k)*chunkDuration + chunkDuration) / meta.Duration
	urls := []string{}
	const margin = 6
	addTrack := func(list []string) {
		if len(list) == 0 {
			return
		}
		start := int(f0*float64(len(list))) - margin
		end := int(f1*float64(len(list))) + margin + 1
		if start < 0 {
			start = 0
		}
		if end > len(list) {
			end = len(list)
		}
		urls = append(urls, list[start:end]...)
	}
	if includeVideo {
		addTrack(sess.sourceVideo)
	}
	if audioIdx >= 0 && audioIdx < len(sess.sourceAudio) {
		addTrack(sess.sourceAudio[audioIdx])
	}
	if len(urls) == 0 {
		return
	}
	sem := make(chan struct{}, max(4, min(m.cfg.PrefetchWorkers, 24)))
	var wg sync.WaitGroup
	for _, u := range urls {
		select {
		case <-sess.ctx.Done():
			wg.Wait()
			return
		case sem <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-sem }()
			_, _ = m.fetchSourceToCache(sess.ctx, sess.Key, u)
		})
	}
	wg.Wait()
}

func (m *DashManager) chunkArgs(sess *DashSession, meta DashMeta, k, totalChunks, audioIdx int) ([]string, string) {
	startTime := float64(k) * chunkDuration
	chunkDur := chunkDuration
	if k == totalChunks-1 {
		rem := meta.Duration - startTime
		if rem < 0.1 {
			rem = 0.1
		}
		chunkDur = rem + 0.5
	}
	streamIdx := 0
	if audioIdx >= 0 {
		streamIdx = audioIdx + 1
	}
	streamDir := filepath.Join(sess.Dir, "chunks", strconv.Itoa(k), fmt.Sprintf("stream_%d", streamIdx))
	args := []string{
		"-nostdin", "-hide_banner", "-loglevel", "error",
		"-protocol_whitelist", "file,http,https,tcp,tls,crypto,data",
		"-ss", fmt.Sprintf("%.3f", startTime),
		"-t", fmt.Sprintf("%.3f", chunkDur),
		"-i", filepath.Join(sess.Dir, "manifest.mpd"),
		"-output_ts_offset", fmt.Sprintf("%.3f", startTime),
	}
	if audioIdx < 0 {
		args = append(args,
			"-map", fmt.Sprintf("0:v:%d", meta.VIndex),
			"-an",
			"-c:v", m.cfg.VideoEncoder,
			"-tag:v", m.cfg.VideoVCodecTag,
			"-b:v", m.cfg.VideoBitrate,
			"-maxrate", m.cfg.VideoMaxrate,
			"-bufsize", m.cfg.VideoBufsize,
		)
	} else {
		audioEncoder := detectAudioEncoder(m.ctx, m.cfg.FFmpeg)
		args = append(args,
			"-map", fmt.Sprintf("0:a:%d", audioIdx),
			"-vn",
			"-c:a", audioEncoder,
			"-b:a", "192k",
			"-ac", "2",
		)
	}
	args = append(args,
		"-f", "hls",
		"-hls_time", "4",
		"-hls_flags", "temp_file",
		"-hls_playlist_type", "event",
		"-hls_segment_filename", filepath.Join(streamDir, "seg_%05d.ts"),
		"-start_number", strconv.Itoa(k*chunkSegments),
		filepath.Join(streamDir, "index.m3u8"),
	)
	return args, streamDir
}

func chunkExpectedSegments(meta DashMeta, k int) int {
	totalSegs := totalSegmentCount(meta.Duration)
	start := k * chunkSegments
	n := chunkSegments
	if start+n > totalSegs {
		n = totalSegs - start
	}
	if n < 0 {
		n = 0
	}
	return n
}

func chunkPartComplete(meta DashMeta, k, audioIdx int, streamDir string) bool {
	n := chunkExpectedSegments(meta, k)
	if n <= 0 {
		return false
	}
	startSeg := k * chunkSegments
	for i := 0; i < n; i++ {
		p := filepath.Join(streamDir, fmt.Sprintf("seg_%05d.ts", startSeg+i))
		if st, err := os.Stat(p); err != nil || st.Size() == 0 {
			return false
		}
	}
	return true
}

func (m *DashManager) runChunkPart(sess *DashSession, meta DashMeta, k, totalChunks, audioIdx int) error {
	args, streamDir := m.chunkArgs(sess, meta, k, totalChunks, audioIdx)
	backoff := []time.Duration{0, 700 * time.Millisecond, 1500 * time.Millisecond, 2500 * time.Millisecond}
	var lastErr error
	for attempt, delay := range backoff {
		if attempt > 0 {
			logWarn("[dash] %s chunk %d stream %d attempt %d failed: %v; retrying", sess.Key, k, audioIdx, attempt, lastErr)
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-sess.ctx.Done():
				timer.Stop()
				return sess.ctx.Err()
			}
		}
		_ = os.RemoveAll(streamDir)
		if err := os.MkdirAll(streamDir, 0755); err != nil {
			lastErr = err
			continue
		}
		cmd := exec.CommandContext(sess.ctx, m.cfg.FFmpeg, args...)
		cmd.Stdin = nil
		cmd.Stdout = nil
		logFile, logErr := os.OpenFile(filepath.Join(sess.Dir, "ffmpeg.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
		if logErr == nil {
			cmd.Stderr = io.MultiWriter(logFile, &sessionTailWriter{sess: sess})
		} else {
			cmd.Stderr = &sessionTailWriter{sess: sess}
		}
		err := cmd.Run()
		if logErr == nil {
			_ = logFile.Close()
		}
		if err == nil && chunkPartComplete(meta, k, audioIdx, streamDir) {
			return nil
		}
		if err == nil {
			err = fmt.Errorf("ffmpeg completed without all expected segments")
		}
		lastErr = err
		if sess.ctx.Err() != nil || sess.isAborted() {
			return sess.ctx.Err()
		}
	}
	return lastErr
}

func (m *DashManager) executeChunk(sess *DashSession, k, totalChunks int) {
	meta := sess.getMeta()
	if !meta.Chunked || meta.Duration <= 0 || m.cfg.FFmpeg == "" {
		m.failSession(sess, "chunked session missing duration or ffmpeg")
		return
	}
	totalSegs := totalSegmentCount(meta.Duration)
	if k*chunkSegments >= totalSegs {
		return
	}
	m.prefetchChunkSource(sess, k, meta, meta.DefaultAudio, true)
	if sess.ctx.Err() != nil || sess.isAborted() {
		return
	}
	var wg sync.WaitGroup
	var videoErr, audioErr error
	wg.Go(func() {
		select {
		case m.videoSem <- struct{}{}:
			defer func() { <-m.videoSem }()
		case <-sess.ctx.Done():
			return
		}
		videoErr = m.runChunkPart(sess, meta, k, totalChunks, -1)
	})
	if meta.AudioCount > 0 {
		wg.Go(func() {
			audioErr = m.runChunkPart(sess, meta, k, totalChunks, meta.DefaultAudio)
		})
	}
	wg.Wait()
	if sess.ctx.Err() != nil || sess.isAborted() {
		return
	}
	if videoErr != nil {
		m.failSession(sess, fmt.Sprintf("chunk %d video failed: %v", k, videoErr))
		return
	}
	if audioErr != nil {
		m.failSession(sess, fmt.Sprintf("chunk %d audio failed: %v", k, audioErr))
		return
	}
	done, failed := sess.recordChunk(k, "")
	if failed > 0 {
		return
	}
	if done == totalChunks {
		m.completeSession(sess)
	}
}

func (m *DashManager) executeAudioChunk(sess *DashSession, audioIdx, k, totalChunks int) {
	meta := sess.getMeta()
	if !meta.Chunked || meta.Duration <= 0 || m.cfg.FFmpeg == "" {
		sess.recordAudioChunk(audioIdx, k, "invalid session")
		return
	}
	m.prefetchChunkSource(sess, k, meta, audioIdx, false)
	if sess.ctx.Err() != nil || sess.isAborted() {
		return
	}
	if err := m.runChunkPart(sess, meta, k, totalChunks, audioIdx); err != nil {
		if sess.ctx.Err() != nil || sess.isAborted() {
			return
		}
		logWarn("[dash] %s audio %d chunk %d failed: %v", sess.Key, audioIdx, k, err)
		sess.recordAudioChunk(audioIdx, k, err.Error())
		return
	}
	sess.recordAudioChunk(audioIdx, k, "")
}

func (m *DashManager) failSession(sess *DashSession, msg string) {
	if sess.isAborted() {
		return
	}
	sess.stateMu.Lock()
	if sess.status != "failed" {
		sess.status = "failed"
		sess.errMsg = msg
	}
	sess.running = false
	sess.pid = 0
	sess.stateMu.Unlock()
	sess.cancel()
	logWarn("[dash] %s failed: %s", sess.Key, msg)
}

func (m *DashManager) completeSession(sess *DashSession) {
	if sess.isAborted() {
		return
	}
	sess.stateMu.Lock()
	if sess.status == "failed" {
		sess.stateMu.Unlock()
		return
	}
	sess.complete = true
	sess.ready = true
	sess.status = "complete"
	sess.running = false
	sess.pid = 0
	sess.stateMu.Unlock()
	_ = os.WriteFile(filepath.Join(sess.Dir, "complete"), []byte("ok\n"), 0644)
	_ = os.RemoveAll(filepath.Join(sess.Dir, "src"))
	logInfo("[dash] %s complete", sess.Key)
}

type sessionTailWriter struct {
	sess *DashSession
}

func (w *sessionTailWriter) Write(p []byte) (int, error) {
	w.sess.appendStderr(string(p))
	return len(p), nil
}

func (m *DashManager) ensureSession(ctx context.Context, dashURL string, requestedAudio int, requestedNames []string) (*DashSession, error) {
	key, err := dashSessionKey(dashURL, m.cfg)
	if err != nil {
		return nil, err
	}
	dir := m.sessionDir(key)

	m.sessionsMu.Lock()
	existing := m.sessions[key]
	if existing != nil {
		status, _, _, running, _ := existing.snapshot()
		if status == "complete" {
			m.sessionsMu.Unlock()
			return existing, nil
		}
		if running {
			m.sessionsMu.Unlock()
			if err := m.waitForReady(ctx, existing); err != nil {
				return nil, err
			}
			return existing, nil
		}
		delete(m.sessions, key)
	}
	m.sessionsMu.Unlock()

	if completed := m.loadCompleted(key, dir); completed != nil {
		m.sessionsMu.Lock()
		m.sessions[key] = completed
		m.sessionsMu.Unlock()
		return completed, nil
	}

	m.startingMu.Lock()
	lock := m.startingLock[key]
	if lock == nil {
		lock = &sync.Mutex{}
		m.startingLock[key] = lock
	}
	m.startingMu.Unlock()
	lock.Lock()
	defer lock.Unlock()

	m.sessionsMu.Lock()
	if existing := m.sessions[key]; existing != nil {
		status, _, _, running, _ := existing.snapshot()
		if status == "complete" || running {
			m.sessionsMu.Unlock()
			if running {
				if err := m.waitForReady(ctx, existing); err != nil {
					return nil, err
				}
			}
			return existing, nil
		}
		delete(m.sessions, key)
	}
	m.sessionsMu.Unlock()
	if completed := m.loadCompleted(key, dir); completed != nil {
		m.sessionsMu.Lock()
		m.sessions[key] = completed
		m.sessionsMu.Unlock()
		return completed, nil
	}
	return m.startSession(ctx, key, dir, dashURL, requestedAudio, requestedNames)
}

func (m *DashManager) getSession(key string) *DashSession {
	m.sessionsMu.Lock()
	defer m.sessionsMu.Unlock()
	return m.sessions[key]
}

func (m *DashManager) deleteSession(key string) {
	m.sessionsMu.Lock()
	delete(m.sessions, key)
	m.sessionsMu.Unlock()
}

func (m *DashManager) cleanup() {
	now := nowMillis()
	m.sessionsMu.Lock()
	keys := make([]string, 0, len(m.sessions))
	for k := range m.sessions {
		keys = append(keys, k)
	}
	sessions := make(map[string]*DashSession, len(keys))
	for _, k := range keys {
		sessions[k] = m.sessions[k]
	}
	m.sessionsMu.Unlock()

	idleMS := m.cfg.IdleTimeout.Milliseconds()
	ttlMS := m.cfg.SessionTTL.Milliseconds()
	for key, s := range sessions {
		last := s.lastAccess.Load()
		if last == 0 {
			s.stateMu.Lock()
			last = s.startedAt
			s.stateMu.Unlock()
		}
		status, _, _, running, _ := s.snapshot()
		if running {
			if now-last > idleMS {
				s.markAborted()
				m.deleteSession(key)
				_ = os.RemoveAll(s.Dir)
				logInfo("[dash] %s idle timeout", key)
			}
		} else if status == "complete" {
			if now-last > ttlMS {
				s.markAborted()
				m.deleteSession(key)
				_ = os.RemoveAll(s.Dir)
				logInfo("[dash] %s cache expired", key)
			}
		} else if status == "failed" {
			if now-last > idleMS {
				s.markAborted()
				m.deleteSession(key)
				_ = os.RemoveAll(s.Dir)
			}
		}
	}
}

func (m *DashManager) killAll() {
	m.sessionsMu.Lock()
	sessions := make([]*DashSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.sessionsMu.Unlock()
	for _, s := range sessions {
		s.markAborted()
	}
}
