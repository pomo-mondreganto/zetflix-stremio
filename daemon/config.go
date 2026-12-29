package main

import (
	"os"
	"strconv"
	"strings"
	"time"
)

const userAgent = "Mozilla/5.0 (Linux; Android 13; Redmi Note 10 Pro) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Mobile Safari/537.36"

type Config struct {
	Port              int
	Host              string
	VideoCodec        string
	VideoBitrate      string
	VideoEncoder      string
	VideoVCodecTag    string
	VideoVCodecString string
	VideoMaxrate      string
	VideoBufsize      string
	CacheRoot         string
	MaxSessions       int
	IdleTimeout       time.Duration
	SessionTTL        time.Duration
	CleanupInterval   time.Duration
	PrefetchWorkers   int
	ChunkWorkers      int
	AudioIndex        *int
	Timezone          *time.Location
	BaseURL           string
	FFmpeg            string
}

func envOr(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

func envInt(name string, def int) int {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func envDurationMS(name string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return def
	}
	return time.Duration(n) * time.Millisecond
}

func findFFmpeg() string {
	candidates := []string{}
	if v := os.Getenv("ZF_FFMPEG"); v != "" {
		candidates = append(candidates, v)
	}
	candidates = append(candidates,
		"/Applications/Stremio.app/Contents/MacOS/ffmpeg",
		"/opt/homebrew/bin/ffmpeg",
		"/usr/local/bin/ffmpeg",
	)
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

func loadConfig() *Config {
	codec := strings.ToLower(envOr("ZF_VIDEO_CODEC", "h264"))
	if codec != "hevc" {
		codec = "h264"
	}
	bitrate := envOr("ZF_VIDEO_BITRATE", map[string]string{"hevc": "4M", "h264": "8M"}[codec])
	maxrate := envOr("ZF_VIDEO_MAXRATE", map[string]string{"hevc": "6M", "h264": "10M"}[codec])
	bufsize := envOr("ZF_VIDEO_BUFSIZE", map[string]string{"hevc": "8M", "h264": "16M"}[codec])
	encoder := "h264_videotoolbox"
	tag := "avc1"
	vcodec := "avc1.640028"
	if codec == "hevc" {
		encoder = "hevc_videotoolbox"
		tag = "hvc1"
		vcodec = "hvc1.1.6.L120.B0"
	}
	cacheRoot := envOr("ZF_CACHE_ROOT", "")
	if cacheRoot == "" {
		cacheRoot = os.TempDir() + "/zetflix-stremio-hls"
	}
	tzName := envOr("ZETFLIX_TZ", "Europe/Moscow")
	tz, err := time.LoadLocation(tzName)
	if err != nil {
		tz, _ = time.LoadLocation("Europe/Moscow")
	}
	if tz == nil {
		tz = time.UTC
	}
	base := envOr("ZETFLIX_BASE", "https://zetflix.run/")
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	var audioIndex *int
	if raw := strings.TrimSpace(os.Getenv("ZF_AUDIO_INDEX")); raw != "" {
		if f, err := strconv.ParseFloat(raw, 64); err == nil && !isNaN(f) {
			n := int(f)
			if f < 0 {
				n = 0
			}
			if float64(n) > f {
				n = int(f)
			}
			audioIndex = &n
		}
	}
	return &Config{
		Port:              envInt("PORT", 7077),
		Host:              envOr("HOST", "0.0.0.0"),
		VideoCodec:        codec,
		VideoBitrate:      bitrate,
		VideoEncoder:      encoder,
		VideoVCodecTag:    tag,
		VideoVCodecString: vcodec,
		VideoMaxrate:      maxrate,
		VideoBufsize:      bufsize,
		CacheRoot:         cacheRoot,
		MaxSessions:       envInt("ZF_MAX_SESSIONS", 4),
		IdleTimeout:       envDurationMS("ZF_IDLE_TIMEOUT_MS", 5*time.Minute),
		SessionTTL:        envDurationMS("ZF_SESSION_TTL_MS", 24*time.Hour),
		CleanupInterval:   envDurationMS("ZF_CLEANUP_INTERVAL_MS", 30*time.Second),
		PrefetchWorkers:   envInt("ZF_PREFETCH_CONCURRENCY", 16),
		ChunkWorkers:      envInt("ZF_CHUNK_WORKERS", 2),
		AudioIndex:        audioIndex,
		Timezone:          tz,
		BaseURL:           base,
		FFmpeg:            findFFmpeg(),
	}
}

func isNaN(f float64) bool {
	return f != f
}
