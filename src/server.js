import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import crypto from 'node:crypto';
import { spawn, execFileSync } from 'node:child_process';
import { Readable } from 'node:stream';
import {
  getCatalog,
  getMeta,
  getStreams,
  normalizeUpstreamUrl,
  USER_AGENT,
  findFfmpeg,
} from './zetflix.js';

const PORT = Number(process.env.PORT || 7077);
const HOST = process.env.HOST || '0.0.0.0';

// Video encoding profile (exposed as app settings via environment).
const VIDEO_CODEC = (process.env.ZF_VIDEO_CODEC || 'h264').toLowerCase() === 'hevc' ? 'hevc' : 'h264';
const VIDEO_BITRATE = process.env.ZF_VIDEO_BITRATE || (VIDEO_CODEC === 'hevc' ? '4M' : '8M');
const VIDEO_ENCODER = VIDEO_CODEC === 'hevc' ? 'hevc_videotoolbox' : 'h264_videotoolbox';
const VIDEO_VCODEC_TAG = VIDEO_CODEC === 'hevc' ? 'hvc1' : 'avc1';
const VIDEO_VCODEC_STRING = VIDEO_CODEC === 'hevc' ? 'hvc1.1.6.L120.B0' : 'avc1.640028';
const VIDEO_MAXRATE = process.env.ZF_VIDEO_MAXRATE || (VIDEO_CODEC === 'hevc' ? '6M' : '10M');
const VIDEO_BUFSIZE = process.env.ZF_VIDEO_BUFSIZE || (VIDEO_CODEC === 'hevc' ? '8M' : '16M');

// Timestamp all log lines for easier correlation with player actions.
{
  const _log = console.log.bind(console);
  const _warn = console.warn.bind(console);
  const _err = console.error.bind(console);
  const stamp = () => new Date().toISOString();
  console.log = (...args) => _log(stamp(), ...args);
  console.warn = (...args) => _warn(stamp(), ...args);
  console.error = (...args) => _err(stamp(), ...args);
}

const MANIFEST = {
  id: 'org.zetflix.stremio',
  version: '1.0.0',
  name: 'Zetflix',
  description: 'Фильмы и сериалы Zetflix (zetflix.run) — каталог, поиск и прямые HLS-потоки.',
  logo: 'https://zetflix.run/templates/zetflix/images/logo.png',
  background: 'https://zetflix.run/templates/zetflix/images/logo.png',
  resources: [
    'catalog',
    // Meta is only for our own catalog ids; Cinemeta provides tt... metadata.
    { name: 'meta', types: ['movie', 'series'], idPrefixes: ['zf:'] },
    // Streams are served both for our ids and for normal Cinemeta tt... items.
    { name: 'stream', types: ['movie', 'series'], idPrefixes: ['zf:', 'tt'] },
  ],
  types: ['movie', 'series'],
  idPrefixes: ['zf:', 'tt'],
  catalogs: [
    {
      type: 'movie',
      id: 'zf_films',
      name: 'Zetflix — Фильмы',
      extra: [{ name: 'skip', isRequired: false }],
    },
    {
      type: 'series',
      id: 'zf_series',
      name: 'Zetflix — Сериалы',
      extra: [{ name: 'skip', isRequired: false }],
    },
    {
      type: 'movie',
      id: 'zf_search',
      name: 'Zetflix — Поиск (фильмы)',
      extra: [{ name: 'search', isRequired: false }],
    },
    {
      type: 'series',
      id: 'zf_search',
      name: 'Zetflix — Поиск (сериалы)',
      extra: [{ name: 'search', isRequired: false }],
    },
  ],
};

function sendJson(res, obj, status = 200) {
  const body = JSON.stringify(obj);
  res.writeHead(status, {
    'content-type': 'application/json; charset=utf-8',
    'content-length': Buffer.byteLength(body),
    'access-control-allow-origin': '*',
    'access-control-allow-headers': '*',
    'cache-control': 'max-age=60',
  });
  res.end(body);
}

function sendHtml(res, html) {
  res.writeHead(200, {
    'content-type': 'text/html; charset=utf-8',
    'content-length': Buffer.byteLength(html),
    'access-control-allow-origin': '*',
  });
  res.end(html);
}

function sendText(res, text, contentType = 'text/plain; charset=utf-8', cacheControl = 'no-cache') {
  const body = Buffer.from(text, 'utf8');
  res.writeHead(200, {
    'content-type': contentType,
    'content-length': body.length,
    'access-control-allow-origin': '*',
    'cache-control': cacheControl,
  });
  res.end(body);
}

function parseExtra(extraRaw, searchParams) {
  const out = {};
  if (extraRaw) {
    const raw = extraRaw.replace(/\.json$/i, '');
    let pairs = new URLSearchParams(raw);
    // Some clients percent-encode the whole extra segment ("search%3Dfoo").
    if (!pairs.has('search') && !pairs.has('skip') && /%3d/i.test(raw)) {
      try {
        pairs = new URLSearchParams(decodeURIComponent(raw));
      } catch {
        // ignore
      }
    }
    for (const [k, v] of pairs) out[k] = v;
  }
  for (const [k, v] of searchParams) {
    if (!(k in out)) out[k] = v;
  }
  return out;
}

const PROXY_HOST_SUFFIXES = ['.showvid.ws', '.interkh.com'];

function isAllowedProxyHost(hostname) {
  const h = String(hostname || '').toLowerCase();
  return PROXY_HOST_SUFFIXES.some((suffix) => h.endsWith(suffix));
}

function isPlaylistResponse(contentType, buf) {
  if (/mpegurl/i.test(contentType)) return true;
  const head = buf.subarray(0, 64).toString('utf8').trimStart();
  return head.startsWith('#EXTM3U');
}

function rewritePlaylist(text, upstreamUrl, proxyBase) {
  const base = upstreamUrl.toString();
  const rewriteUri = (raw) => {
    const s = String(raw).trim();
    if (!s) return s;
    let abs;
    try {
      abs = new URL(s, base);
    } catch {
      return s;
    }
    try {
      abs = normalizeUpstreamUrl(abs.toString());
    } catch {
      return s;
    }
    // Everything goes back through the proxy: the CDN binds its signed URLs
    // to the exact User-Agent, and the player would send its own UA. The proxy
    // supplies the app's UA for both playlists and media segments.
    return `${proxyBase}?url=${encodeURIComponent(abs.toString())}`;
  };

  let out = text.replace(/URI="([^"]*)"/g, (_m, uri) => `URI="${rewriteUri(uri)}"`);
  out = out
    .split(/\r?\n/)
    .map((line) => (!line || line.startsWith('#') ? line : rewriteUri(line)))
    .join('\n');
  return out;
}

async function serveHlsProxy(req, res, url) {
  const raw = url.searchParams.get('url');
  if (!raw) return sendJson(res, { err: 'missing url' }, 400);

  let upstream;
  try {
    upstream = normalizeUpstreamUrl(raw);
  } catch {
    return sendJson(res, { err: 'bad url' }, 400);
  }
  if (upstream.protocol !== 'https:' && upstream.protocol !== 'http:') {
    return sendJson(res, { err: 'bad protocol' }, 400);
  }
  if (!isAllowedProxyHost(upstream.hostname)) {
    return sendJson(res, { err: 'host not allowed' }, 403);
  }

  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), 30000);
  try {
    const upstreamHeaders = {
      'user-agent': USER_AGENT,
      accept: '*/*',
      referer: 'https://zetflix.run/',
    };
    if (req.headers.range) upstreamHeaders.range = req.headers.range;

    const up = await fetch(upstream, {
      redirect: 'follow',
      signal: ctrl.signal,
      headers: upstreamHeaders,
    });

    const contentType = up.headers.get('content-type') || '';
    const isPlaylist = /mpegurl/i.test(contentType);

    if (!isPlaylist) {
      // Media segment: pass through with the app UA and preserve Range/206.
      const headers = {
        'content-type': contentType || 'application/octet-stream',
        'access-control-allow-origin': '*',
        'cache-control': 'public, max-age=300',
      };
      for (const h of ['content-length', 'content-range', 'accept-ranges']) {
        const v = up.headers.get(h);
        if (v) headers[h] = v;
      }
      res.writeHead(up.status, headers);
      if (up.body) {
        Readable.fromWeb(up.body).pipe(res);
      } else {
        res.end();
      }
      return;
    }

    if (!up.ok) {
      res.writeHead(502, { 'content-type': 'text/plain', 'access-control-allow-origin': '*' });
      return res.end(`upstream ${up.status}`);
    }

    const buf = Buffer.from(await up.arrayBuffer());
    if (!isPlaylistResponse(contentType, buf)) {
      res.writeHead(200, {
        'content-type': contentType || 'application/octet-stream',
        'content-length': buf.length,
        'access-control-allow-origin': '*',
      });
      return res.end(buf);
    }

    let baseUrl = upstream;
    try {
      baseUrl = normalizeUpstreamUrl(up.url || upstream.toString());
    } catch {
      // keep upstream
    }
    const proto = req.headers['x-forwarded-proto'] || 'http';
    const host = req.headers['x-forwarded-host'] || req.headers.host || `localhost:${PORT}`;
    const proxyBase = `${proto}://${host}/hls`;
    const rewritten = rewritePlaylist(buf.toString('utf8'), baseUrl, proxyBase);
    const out = Buffer.from(rewritten, 'utf8');
    res.writeHead(200, {
      'content-type': 'application/vnd.apple.mpegurl',
      'content-length': out.length,
      'access-control-allow-origin': '*',
      'cache-control': 'no-cache',
    });
    res.end(out);
  } catch (err) {
    console.warn('[hls] proxy failed:', err.message);
    if (!res.headersSent) {
      res.writeHead(502, { 'content-type': 'text/plain', 'access-control-allow-origin': '*' });
    }
    res.end('bad gateway');
  } finally {
    clearTimeout(timer);
  }
}

// ---------------------------------------------------------------------------
// High-quality DASH → HLS remux sessions
// ---------------------------------------------------------------------------
// The site's HLS ladder is capped at ~530p / ~0.7 Mbps for series, while the
// DASH manifest carries the 1080p-class VP9/AV1 video at 5-10x the bitrate.
// Stremio's player is hls.js-only, so we remux DASH to fMP4 HLS with ffmpeg:
// video is stream-copied (no quality loss) and Opus audio is transcoded to AAC
// (WebKit MSE supports vp09+mp4a, not Opus-in-MP4).

const DASH_CACHE_ROOT = process.env.ZF_CACHE_ROOT || path.join(os.tmpdir(), 'zetflix-stremio-hls');
const DASH_MAX_SESSIONS = Number(process.env.ZF_MAX_SESSIONS || 4);
const DASH_IDLE_TIMEOUT_MS = Number(process.env.ZF_IDLE_TIMEOUT_MS || 5 * 60 * 1000);
const DASH_SESSION_TTL_MS = Number(process.env.ZF_SESSION_TTL_MS || 24 * 60 * 60 * 1000);
const DASH_CLEANUP_INTERVAL_MS = Number(process.env.ZF_CLEANUP_INTERVAL_MS || 30 * 1000);
const PREFETCH_CONCURRENCY = Number(process.env.ZF_PREFETCH_CONCURRENCY || 16);
const dashSessions = new Map();
const dashStarting = new Map();
const sourceInflight = new Map();

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

function dashSessionKey(dashUrl) {
  const u = normalizeUpstreamUrl(dashUrl);
  const profile =
    VIDEO_CODEC === 'h264' && VIDEO_BITRATE === '8M'
      ? 'v5'
      : `v5-${VIDEO_CODEC}-${VIDEO_BITRATE}`;
  return crypto
    .createHash('sha256')
    .update(`${u.hostname}${u.pathname}|${profile}`)
    .digest('hex')
    .slice(0, 16);
}

let cachedAudioEncoder = null;

function dashAudioEncoder() {
  if (cachedAudioEncoder) return cachedAudioEncoder;
  const ffmpeg = findFfmpeg();
  if (!ffmpeg) return 'aac';
  try {
    const out = execFileSync(ffmpeg, ['-hide_banner', '-encoders'], {
      encoding: 'utf8',
      timeout: 5000,
      stdio: ['ignore', 'pipe', 'ignore'],
    });
    cachedAudioEncoder = /\baac_at\b/.test(out) ? 'aac_at' : 'aac';
  } catch {
    cachedAudioEncoder = 'aac';
  }
  return cachedAudioEncoder;
}

function parseMpdVideo(mpd) {
  let best = null;
  let videoCount = 0;
  const repRe = /<Representation\b([^>]*)>/g;
  let m;
  while ((m = repRe.exec(mpd))) {
    const attrs = m[1];
    if (!/mimeType="video\//i.test(attrs)) continue;
    const index = videoCount++;
    const width = Number((/(?:^|\s)width="(\d+)"/.exec(attrs) || [])[1] || 0);
    const height = Number((/(?:^|\s)height="(\d+)"/.exec(attrs) || [])[1] || 0);
    const bandwidth = Number((/(?:^|\s)bandwidth="(\d+)"/.exec(attrs) || [])[1] || 0);
    const codecs = (/codecs="([^"]+)"/.exec(attrs) || [])[1] || '';
    if (!best || bandwidth > best.bandwidth) best = { index, width, height, bandwidth, codecs };
  }
  return best;
}

function hlsVideoCodec(codecs) {
  const c = String(codecs || '').trim();
  const low = c.toLowerCase();
  if (low.startsWith('vp09.')) return c.split('.').slice(0, 4).join('.');
  if (low.startsWith('av01.')) return c.split('.').slice(0, 3).join('.');
  return c;
}

function hlsAttr(value) {
  return String(value ?? '')
    .replace(/[\r\n"]/g, ' ')
    .trim();
}

function guessAudioLang(name) {
  const s = String(name || '').toLowerCase();
  if (/eng|english|англ/.test(s)) return 'eng';
  if (/укр|ukr|україн/.test(s)) return 'ukr';
  if (/jpn|japanese|япон/.test(s)) return 'jpn';
  if (/kor|korean|корей/.test(s)) return 'kor';
  if (/оригинал|рус|russian|hdrezka|lostfilm|newstudio|tvshows|novafilm|rezka|дубл|дубляж/.test(s)) {
    return 'rus';
  }
  return '';
}

function mergeAudioNames(storedNames, requestedNames, audioCount) {
  const stored = Array.isArray(storedNames) ? storedNames : [];
  const requested = Array.isArray(requestedNames) ? requestedNames : [];
  const out = [];
  for (let i = 0; i < audioCount; i++) {
    const name = hlsAttr(requested[i] ?? stored[i] ?? '');
    out.push(name || `Audio ${i + 1}`);
  }
  return out;
}

function unescapeXml(s) {
  return String(s || '')
    .replace(/&amp;/g, '&')
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'");
}

function sourceCacheKey(url) {
  const u = normalizeUpstreamUrl(url);
  return crypto.createHash('sha256').update(`${u.hostname}${u.pathname}`).digest('hex').slice(0, 32);
}

function sourceCacheFile(key, url) {
  return path.join(DASH_CACHE_ROOT, key, 'src', sourceCacheKey(url));
}

async function fetchSourceToCache(key, targetUrl, externalSignal) {
  const file = sourceCacheFile(key, targetUrl);
  try {
    if (fs.statSync(file).size > 0) return file;
  } catch {
    // not cached yet
  }
  if (sourceInflight.has(file)) return sourceInflight.get(file);
  const p = (async () => {
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), 30000);
    const onAbort = () => ctrl.abort();
    if (externalSignal) {
      if (externalSignal.aborted) ctrl.abort();
      else externalSignal.addEventListener('abort', onAbort, { once: true });
    }
    try {
      const up = await fetch(normalizeUpstreamUrl(targetUrl), {
        headers: { 'user-agent': USER_AGENT, referer: 'https://zetflix.run/', accept: '*/*' },
        redirect: 'follow',
        signal: ctrl.signal,
      });
      if (!up.ok) throw new Error(`source HTTP ${up.status}`);
      const buf = Buffer.from(await up.arrayBuffer());
      // Don't resurrect a cache dir that was removed by an idle timeout.
      if (externalSignal?.aborted) throw new Error('aborted');
      fs.mkdirSync(path.dirname(file), { recursive: true });
      const tmp = `${file}.${process.pid}.${Date.now()}.tmp`;
      fs.writeFileSync(tmp, buf);
      fs.renameSync(tmp, file);
      return file;
    } finally {
      clearTimeout(timer);
      externalSignal?.removeEventListener('abort', onAbort);
    }
  })();
  sourceInflight.set(file, p);
  try {
    return await p;
  } finally {
    sourceInflight.delete(file);
  }
}

function parsePrefetchUrls(mpd, mpdUrl) {
  const baseM = /<BaseURL>\s*([^<]+?)\s*<\/BaseURL>/i.exec(mpd);
  let base;
  try {
    base = normalizeUpstreamUrl(new URL(baseM ? baseM[1].trim() : '', mpdUrl).toString()).toString();
  } catch {
    return { urls: [], audioCount: 0 };
  }
  if (!base.endsWith('/')) base += '/';

  const reps = [];
  const repRe = /<Representation\b([^>]*)>([\s\S]*?)<\/Representation>/g;
  let m;
  while ((m = repRe.exec(mpd))) {
    const attrs = m[1];
    const body = m[2];
    const mime = (/mimeType="([^"]+)"/.exec(attrs) || [])[1] || '';
    const isVideo = /^video\//i.test(mime);
    const isAudio = /^audio\//i.test(mime);
    if (!isVideo && !isAudio) continue;
    const bandwidth = Number((/(?:^|\s)bandwidth="(\d+)"/.exec(attrs) || [])[1] || 0);
    const repId = (/\sid="([^"]+)"/.exec(attrs) || [])[1] || '';
    const st = /<SegmentTemplate\b([^>]*)>/.exec(body);
    if (!st) continue;
    const sa = st[1];
    const initRel = unescapeXml((/initialization="([^"]+)"/.exec(sa) || [])[1] || '');
    const mediaRel = unescapeXml((/media="([^"]+)"/.exec(sa) || [])[1] || '');
    if (!mediaRel) continue;
    const startNumber = Number((/startNumber="(\d+)"/.exec(sa) || [])[1] || 1);
    const timelineM = /<SegmentTimeline>([\s\S]*?)<\/SegmentTimeline>/.exec(body);
    if (!timelineM) continue;
    const entries = [];
    let t = 0;
    const sRe = /<S\s+([^/>]*)/g;
    let sm;
    while ((sm = sRe.exec(timelineM[1]))) {
      const a = sm[1];
      const tm = /t="(\d+)"/.exec(a);
      if (tm) t = Number(tm[1]);
      const dm = /d="(\d+)"/.exec(a);
      if (!dm) continue;
      const d = Number(dm[1]);
      const r = Number((/r="(\d+)"/.exec(a) || [])[1] || 0);
      for (let i = 0; i <= r; i++) {
        entries.push({ t, d });
        t += d;
      }
    }
    if (!entries.length) continue;
    reps.push({ isVideo, isAudio, bandwidth, repId, initRel, mediaRel, startNumber, entries });
  }

  const bestVideo = reps.filter((r) => r.isVideo).sort((a, b) => b.bandwidth - a.bandwidth)[0];
  const audioReps = reps.filter((r) => r.isAudio);
  const audioCount = audioReps.length;
  if (!bestVideo) return { urls: [], audioCount };

  const build = (rep) => {
    const fill = (rel, number, t) =>
      rel
        .replace(/\$RepresentationID\$/g, rep.repId)
        .replace(/\$Bandwidth\$/g, String(rep.bandwidth))
        .replace(/\$Number\$/g, String(number))
        .replace(/\$Time\$/g, String(t ?? 0));
    const urls = [];
    if (rep.initRel) urls.push(base + fill(rep.initRel, rep.startNumber, rep.entries[0].t));
    rep.entries.forEach((e, i) => {
      urls.push(base + fill(rep.mediaRel, rep.startNumber + i, e.t));
    });
    return urls;
  };

  const videoUrls = build(bestVideo);
  const audioUrlsList = audioReps.map((r) => build(r));
  const out = [];
  const maxLen = Math.max(videoUrls.length, ...audioUrlsList.map((a) => a.length), 0);
  for (let i = 0; i < maxLen; i++) {
    if (videoUrls[i]) out.push(videoUrls[i]);
    for (const audioUrls of audioUrlsList) {
      if (audioUrls[i]) out.push(audioUrls[i]);
    }
  }
  return { urls: out, audioCount };
}

function startSourcePrefetch(session, urls) {
  if (!urls.length || PREFETCH_CONCURRENCY <= 0) return;
  let next = 0;
  let done = 0;
  const total = urls.length;
  const worker = async () => {
    for (;;) {
      if (session.aborted || session.status === 'failed' || session.status === 'complete') return;
      const i = next++;
      if (i >= total) return;
      try {
        await fetchSourceToCache(session.key, urls[i], session.abortController?.signal);
      } catch {
        // ffmpeg will hit /dashbase and can retry; don't abort prefetch on one miss
      }
      done++;
      if (done === total) console.log(`[dash] ${session.key} source prefetched (${total} files)`);
    }
  };
  Promise.all(Array.from({ length: PREFETCH_CONCURRENCY }, worker)).catch(() => {});
}

function rewriteMpd(mpd, mpdUrl, localBase, key) {
  let text = mpd.replace(/\.interkh\.com/gi, '.showvid.ws');
  let replaced = 0;
  text = text.replace(/<BaseURL>\s*([^<]+?)\s*<\/BaseURL>/gi, (match, raw) => {
    let base;
    try {
      const abs = new URL(raw.trim(), mpdUrl);
      base = normalizeUpstreamUrl(abs.toString()).toString();
    } catch {
      return match;
    }
    if (!base.endsWith('/')) base += '/';
    const b64 = Buffer.from(base, 'utf8').toString('base64url');
    replaced++;
    return `<BaseURL>${localBase}/dashbase/${key}/${b64}/</BaseURL>`;
  });
  return { text, replaced };
}

function pruneDashCache(keepKey = null) {
  try {
    fs.mkdirSync(DASH_CACHE_ROOT, { recursive: true });
    const dirs = fs
      .readdirSync(DASH_CACHE_ROOT, { withFileTypes: true })
      .filter((d) => d.isDirectory())
      .map((d) => {
        const p = path.join(DASH_CACHE_ROOT, d.name);
        let mtime = 0;
        try {
          mtime = fs.statSync(p).mtimeMs;
        } catch {
          // ignore
        }
        return { name: d.name, p, mtime };
      })
      .sort((a, b) => a.mtime - b.mtime);
    let count = dirs.length;
    for (const e of dirs) {
      if (count <= DASH_MAX_SESSIONS) break;
      if (e.name === keepKey) continue;
      const sess = dashSessions.get(e.name);
      if (sess && sess.process && sess.process.exitCode === null) continue;
      try {
        fs.rmSync(e.p, { recursive: true, force: true });
        dashSessions.delete(e.name);
        count--;
      } catch {
        // ignore
      }
    }
  } catch {
    // ignore
  }
}

function initDashCache() {
  try {
    fs.mkdirSync(DASH_CACHE_ROOT, { recursive: true });
    for (const d of fs.readdirSync(DASH_CACHE_ROOT, { withFileTypes: true })) {
      if (!d.isDirectory()) continue;
      const dir = path.join(DASH_CACHE_ROOT, d.name);
      const metaPath = path.join(dir, 'session.json');
      const idx = path.join(dir, 'stream_0', 'index.m3u8');
      let complete = false;
      try {
        const meta = JSON.parse(fs.readFileSync(metaPath, 'utf8'));
        complete =
          meta?.format === 5 &&
          fs.existsSync(idx) &&
          fs.readFileSync(idx, 'utf8').includes('#EXT-X-ENDLIST');
      } catch {
        // old/invalid session format -> delete
      }
      if (!complete) {
        try {
          fs.rmSync(dir, { recursive: true, force: true });
        } catch {
          // ignore
        }
      }
    }
    pruneDashCache(null);
  } catch {
    // ignore
  }
}

async function waitForDashReady(session) {
  const deadline = Date.now() + 45000;
  const audioCount = Math.max(0, Number(session.meta?.audioCount) || 0);
  const streamCount = audioCount + 1;
  while (Date.now() < deadline) {
    if (session.aborted) throw new Error('session aborted');
    if (session.status === 'failed') throw new Error(session.error || 'ffmpeg failed');
    if (session.status === 'complete') return session;
    let allReady = true;
    for (let i = 0; i < streamCount; i++) {
      const sdir = path.join(session.dir, `stream_${i}`);
      const idxPath = path.join(sdir, 'index.m3u8');
      try {
        if (!fs.existsSync(idxPath)) {
          allReady = false;
          break;
        }
        const txt = fs.readFileSync(idxPath, 'utf8');
        if (!txt.includes('#EXTINF')) {
          allReady = false;
          break;
        }
        const seg = txt.match(/^(seg_\d+\.(?:m4s|ts))\s*$/m);
        if (!seg || !fs.existsSync(path.join(sdir, seg[1]))) {
          allReady = false;
          break;
        }
      } catch {
        allReady = false;
        break;
      }
    }
    if (allReady) {
      session.ready = true;
      if (session.status === 'starting') session.status = 'running';
      return session;
    }
    await sleep(200);
  }
  session.status = 'failed';
  session.error = `timed out waiting for first segments${session.stderrTail ? ': ' + session.stderrTail.slice(-300) : ''}`;
  try {
    session.process?.kill('SIGKILL');
  } catch {
    // ignore
  }
  throw new Error(session.error);
}

function loadCompletedDashSession(key, dir) {
  try {
    const idx = path.join(dir, 'stream_0', 'index.m3u8');
    const metaPath = path.join(dir, 'session.json');
    if (!fs.existsSync(idx) || !fs.existsSync(metaPath)) return null;
    const meta = JSON.parse(fs.readFileSync(metaPath, 'utf8'));
    if (meta?.format !== 5) return null;
    if (!fs.readFileSync(idx, 'utf8').includes('#EXT-X-ENDLIST')) return null;
    const now = Date.now();
    return {
      key,
      dir,
      meta,
      process: null,
      status: 'complete',
      complete: true,
      ready: true,
      error: null,
      startedAt: meta.createdAt || now,
      lastAccess: now,
      aborted: false,
    };
  } catch {
    return null;
  }
}

async function startDashSession(key, dir, dashUrl, requestedAudio = 0, requestedAudioNames = []) {
  let upstream;
  try {
    upstream = normalizeUpstreamUrl(dashUrl);
  } catch {
    throw new Error('bad dash url');
  }
  if (!isAllowedProxyHost(upstream.hostname)) throw new Error('dash host not allowed');

  try {
    fs.rmSync(dir, { recursive: true, force: true });
  } catch {
    // ignore
  }
  fs.mkdirSync(dir, { recursive: true });
  pruneDashCache(key);

  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), 20000);
  let mpdText;
  try {
    const res = await fetch(upstream, {
      headers: { 'user-agent': USER_AGENT, referer: 'https://zetflix.run/', accept: '*/*' },
      signal: ctrl.signal,
    });
    if (!res.ok) throw new Error(`MPD HTTP ${res.status}`);
    mpdText = await res.text();
  } finally {
    clearTimeout(timer);
  }

  const best = parseMpdVideo(mpdText);
  if (!best) throw new Error('no video track in DASH manifest');
  const prefetch = parsePrefetchUrls(mpdText, upstream.toString());
  const audioCount = prefetch.audioCount;
  const prefetchUrls = prefetch.urls;
  const defaultAudio =
    audioCount > 0 && requestedAudio >= 0 && requestedAudio < audioCount ? requestedAudio : 0;
  const audioNames = mergeAudioNames([], requestedAudioNames, audioCount);

  const localBase = `http://127.0.0.1:${PORT}`;
  const rewritten = rewriteMpd(mpdText, upstream, localBase, key);
  if (!rewritten.replaced) throw new Error('DASH manifest has no BaseURL');
  fs.writeFileSync(path.join(dir, 'manifest.mpd'), rewritten.text);

  const meta = {
    key,
    width: best.width,
    height: best.height,
    bandwidth: best.bandwidth || 7000000,
    vcodec: VIDEO_VCODEC_STRING,
    vindex: best.index ?? 0,
    format: 5,
    audioCount,
    audioNames,
    defaultAudio,
    createdAt: Date.now(),
  };
  fs.writeFileSync(path.join(dir, 'session.json'), JSON.stringify(meta));

  for (let i = 0; i <= audioCount; i++) {
    fs.mkdirSync(path.join(dir, `stream_${i}`), { recursive: true });
  }

  const ffmpeg = findFfmpeg();
  if (!ffmpeg) throw new Error('ffmpeg not found (set ZF_FFMPEG)');

  const audioEncoder = dashAudioEncoder();
  const inputMaps = ['-map', `0:v:${best.index ?? 0}`];
  const varParts = [audioCount > 0 ? 'v:0,agroup:aud' : 'v:0'];
  for (let i = 0; i < audioCount; i++) {
    inputMaps.push('-map', `0:a:${i}`);
    const lang = guessAudioLang(audioNames[i]);
    varParts.push(`a:${i},agroup:aud${lang ? `,language:${lang}` : ''}${i === defaultAudio ? ',default:yes' : ''}`);
  }
  const args = [
    '-nostdin',
    '-hide_banner',
    '-loglevel',
    'error',
    '-protocol_whitelist',
    'file,http,https,tcp,tls,crypto,data',
    '-i',
    path.join(dir, 'manifest.mpd'),
    ...inputMaps,
    '-c:v',
    VIDEO_ENCODER,
    '-tag:v',
    VIDEO_VCODEC_TAG,
    '-b:v',
    VIDEO_BITRATE,
    '-maxrate',
    VIDEO_MAXRATE,
    '-bufsize',
    VIDEO_BUFSIZE,
    ...(audioCount > 0 ? ['-c:a', audioEncoder, '-b:a', '192k', '-ac', '2'] : []),
    '-f',
    'hls',
    '-hls_time',
    '4',
    '-hls_playlist_type',
    'event',
    '-hls_segment_filename',
    path.join(dir, 'stream_%v', 'seg_%05d.ts'),
    '-master_pl_name',
    'master.m3u8',
    '-var_stream_map',
    varParts.join(' '),
    path.join(dir, 'stream_%v', 'index.m3u8'),
  ];

  const logStream = fs.createWriteStream(path.join(dir, 'ffmpeg.log'), { flags: 'a' });
  const proc = spawn(ffmpeg, args, { stdio: ['ignore', 'ignore', 'pipe'] });
  const session = {
    key,
    dir,
    meta,
    process: proc,
    status: 'starting',
    complete: false,
    ready: false,
    error: null,
    stderrTail: '',
    logStream,
    startedAt: Date.now(),
    lastAccess: Date.now(),
    aborted: false,
    abortController: new AbortController(),
  };
  dashSessions.set(key, session);
  startSourcePrefetch(session, prefetchUrls);

  proc.stderr.on('data', (chunk) => {
    const s = chunk.toString();
    session.stderrTail = (session.stderrTail + s).slice(-4000);
    try {
      logStream.write(s);
    } catch {
      // ignore
    }
  });
  proc.on('error', (err) => {
    session.status = 'failed';
    session.error = err.message;
  });
  proc.on('exit', (code, signal) => {
    try {
      logStream.end();
    } catch {
      // ignore
    }
    if (session.aborted) return;
    if (code === 0) {
      session.complete = true;
      session.ready = true;
      session.status = 'complete';
      session.process = null;
      try {
        fs.rmSync(path.join(session.dir, 'src'), { recursive: true, force: true });
      } catch {
        // ignore
      }
      console.log(`[dash] ${key} complete`);
    } else if (session.status !== 'failed') {
      session.status = 'failed';
      session.process = null;
      session.error = `ffmpeg exited ${code ?? signal}: ${session.stderrTail.slice(-300)}`;
      console.warn(`[dash] ${key} failed:`, session.error);
    }
  });

  await waitForDashReady(session);
  console.log(
    `[dash] ${key} started (${meta.width}x${meta.height}, ${meta.vcodec || 'unknown'}, ${audioCount} audio tracks, default ${defaultAudio})`,
  );
  return session;
}

async function ensureDashSession(dashUrl, { defaultAudio = 0, audioNames = [] } = {}) {
  const key = dashSessionKey(dashUrl);
  const dir = path.join(DASH_CACHE_ROOT, key);
  const existing = dashSessions.get(key);
  if (existing) {
    if (existing.status === 'complete') return existing;
    if (existing.process && existing.process.exitCode === null) {
      await waitForDashReady(existing);
      return existing;
    }
    dashSessions.delete(key);
  }

  const completed = loadCompletedDashSession(key, dir);
  if (completed) {
    dashSessions.set(key, completed);
    return completed;
  }

  if (dashStarting.has(key)) return dashStarting.get(key);
  const p = startDashSession(key, dir, dashUrl, defaultAudio, audioNames);
  dashStarting.set(key, p);
  try {
    return await p;
  } finally {
    dashStarting.delete(key);
  }
}

async function serveDashMaster(req, res, url) {
  const raw = url.searchParams.get('url');
  if (!raw) return sendJson(res, { err: 'missing url' }, 400);

  let requestedNames = [];
  const audiosRaw = url.searchParams.get('audios');
  if (audiosRaw) {
    try {
      const parsed = JSON.parse(Buffer.from(audiosRaw, 'base64url').toString('utf8'));
      if (Array.isArray(parsed)) requestedNames = parsed.map((x) => String(x ?? ''));
    } catch {
      // ignore malformed audio names
    }
  }
  const audioRaw = Number(url.searchParams.get('audio'));
  const requestedAudio = Number.isFinite(audioRaw) && audioRaw >= 0 ? Math.floor(audioRaw) : 0;

  let session;
  try {
    session = await ensureDashSession(raw, { defaultAudio: requestedAudio, audioNames: requestedNames });
  } catch (err) {
    console.warn('[dash] start failed:', err.message);
    res.writeHead(502, {
      'content-type': 'text/plain; charset=utf-8',
      'access-control-allow-origin': '*',
    });
    return res.end(`dash error: ${err.message}`);
  }

  session.lastAccess = Date.now();
  const meta = session.meta;
  const audioCount = Math.max(0, Number(meta.audioCount) || 0);
  const defaultAudio = requestedAudio >= 0 && requestedAudio < audioCount ? requestedAudio : 0;
  const audioNames = mergeAudioNames(meta.audioNames, requestedNames, audioCount);
  meta.audioNames = audioNames;
  meta.defaultAudio = defaultAudio;
  console.log(
    `[dash] ${session.key} master (audio ${defaultAudio}/${audioCount}) origin=${req.headers.origin || '-'}`,
  );

  const proto = req.headers['x-forwarded-proto'] || 'http';
  const host = req.headers['x-forwarded-host'] || req.headers.host || `localhost:${PORT}`;
  const base = `${proto}://${host}`;
  const streamBase = `${base}/dash-hls/${session.key}`;
  const lines = ['#EXTM3U', '#EXT-X-VERSION:3'];

  // Default (original) audio first so its track ID is stable across episodes.
  const audioOrder = [];
  if (audioCount > 0) audioOrder.push(defaultAudio);
  for (let i = 0; i < audioCount; i++) {
    if (i !== defaultAudio) audioOrder.push(i);
  }
  for (const sourceIndex of audioOrder) {
    const name = audioNames[sourceIndex] || `Audio ${sourceIndex + 1}`;
    const lang = guessAudioLang(name);
    const isDefault = sourceIndex === defaultAudio;
    const mediaAttrs = [
      'TYPE=AUDIO',
      'GROUP-ID="aud"',
      `NAME="${hlsAttr(name)}"`,
      ...(lang ? [`LANGUAGE="${lang}"`] : []),
      'CHANNELS="2"',
      `DEFAULT=${isDefault ? 'YES' : 'NO'}`,
      `AUTOSELECT=${isDefault ? 'YES' : 'NO'}`,
      `URI="${streamBase}/stream_${sourceIndex + 1}/index.m3u8"`,
    ];
    lines.push(`#EXT-X-MEDIA:${mediaAttrs.join(',')}`);
  }

  const codecs = [meta.vcodec || 'avc1.640028', audioCount > 0 ? 'mp4a.40.2' : '']
    .filter(Boolean)
    .join(',');
  const bandwidth = Math.round((meta.bandwidth || 7000000) + (audioCount > 0 ? 192000 : 0));
  const streamAttrs = [`BANDWIDTH=${bandwidth}`];
  if (meta.width && meta.height) streamAttrs.push(`RESOLUTION=${meta.width}x${meta.height}`);
  if (codecs) streamAttrs.push(`CODECS="${codecs}"`);
  if (audioCount > 0) streamAttrs.push('AUDIO="aud"');
  lines.push(`#EXT-X-STREAM-INF:${streamAttrs.join(',')}`);
  lines.push(`${streamBase}/stream_0/index.m3u8`);
  lines.push('');
  return sendText(res, lines.join('\n'), 'application/vnd.apple.mpegurl', 'no-cache');
}

function serveDashFile(req, res, pathname) {
  const m = pathname.match(
    /^\/dash-hls\/([a-f0-9]{16})\/(stream_\d+)\/(index\.m3u8|seg_\d{5}\.ts)$/,
  );
  if (!m) return sendJson(res, { err: 'not found' }, 404);
  const [, key, streamDir, file] = m;
  const session = dashSessions.get(key);
  if (session) session.lastAccess = Date.now();
  const p = path.join(DASH_CACHE_ROOT, key, streamDir, file);
  if (file === 'index.m3u8') {
    console.log(
      `[dash] ${key} ${streamDir} playlist origin=${req.headers.origin || '-'}${
        req.headers.range ? ' range=' + req.headers.range : ''
      }`,
    );
    let text;
    try {
      text = fs.readFileSync(p, 'utf8');
    } catch {
      return sendJson(res, { err: 'not found' }, 404);
    }
    if (text.includes('#EXT-X-ENDLIST')) {
      text = text.replace('#EXT-X-PLAYLIST-TYPE:EVENT', '#EXT-X-PLAYLIST-TYPE:VOD');
    } else if (!/#EXT-X-START:/.test(text)) {
      text = text.replace('#EXTM3U', '#EXTM3U\n#EXT-X-START:TIME-OFFSET=0');
    }
    return sendBufferWithRange(
      req,
      res,
      Buffer.from(text, 'utf8'),
      'application/vnd.apple.mpegurl',
      'no-cache',
    );
  }

  const segMatch = /^seg_(\d+)\.ts$/.exec(file);
  if (segMatch && session) {
    const idx = Number(segMatch[1]);
    session.lastSegByStream ||= {};
    const prev = session.lastSegByStream[streamDir];
    if (prev === undefined || Math.abs(idx - prev) > 3) {
      console.log(
        `[dash] ${key} ${streamDir} seg ${idx}${req.headers.range ? ' range=' + req.headers.range : ''}`,
      );
    }
    session.lastSegByStream[streamDir] = idx;
  }

  return serveLocalFile(req, res, p, 'video/mp2t', 'public, max-age=3600');
}

function sendBufferWithRange(req, res, buf, contentType, cacheControl) {
  let start = 0;
  let end = buf.length - 1;
  let status = 200;
  const range = req.headers.range;
  if (range) {
    const m = /bytes=(\d*)-(\d*)/.exec(range);
    if (m) {
      if (m[1]) start = Number(m[1]);
      if (m[2]) end = Number(m[2]);
      else if (!m[1]) start = Math.max(0, buf.length - Number(m[2] || 0));
      if (start <= end && start < buf.length) {
        status = 206;
      } else {
        res.writeHead(416, { 'content-range': `bytes */${buf.length}` });
        return res.end();
      }
    }
  }
  const body = buf.subarray(start, end + 1);
  const headers = {
    'content-type': contentType || 'application/octet-stream',
    'content-length': body.length,
    'accept-ranges': 'bytes',
    'access-control-allow-origin': '*',
    'cache-control': cacheControl || 'no-cache',
  };
  if (status === 206) headers['content-range'] = `bytes ${start}-${end}/${buf.length}`;
  res.writeHead(status, headers);
  return res.end(body);
}

function serveLocalFile(req, res, file, contentType, cacheControl) {
  let st;
  try {
    st = fs.statSync(file);
  } catch {
    return sendJson(res, { err: 'not found' }, 404);
  }
  let start = 0;
  let end = st.size - 1;
  let status = 200;
  const range = req.headers.range;
  if (range) {
    const m = /bytes=(\d*)-(\d*)/.exec(range);
    if (m) {
      if (m[1]) start = Number(m[1]);
      if (m[2]) end = Number(m[2]);
      else if (!m[1]) start = Math.max(0, st.size - Number(m[2] || 0));
      if (start <= end && start < st.size) {
        status = 206;
      } else {
        res.writeHead(416, { 'content-range': `bytes */${st.size}` });
        return res.end();
      }
    }
  }
  const headers = {
    'content-type': contentType || 'application/octet-stream',
    'content-length': end - start + 1,
    'accept-ranges': 'bytes',
    'access-control-allow-origin': '*',
    'cache-control': cacheControl || 'public, max-age=300',
  };
  if (status === 206) headers['content-range'] = `bytes ${start}-${end}/${st.size}`;
  res.writeHead(status, headers);
  const stream = fs.createReadStream(file, { start, end });
  stream.on('error', () => res.destroy());
  res.on('close', () => stream.destroy());
  stream.pipe(res);
  return undefined;
}

async function serveDashBase(req, res, url, pathname) {
  const m = pathname.match(/^\/dashbase\/([a-f0-9]{16})\/([A-Za-z0-9_-]+)\/(.*)$/);
  if (!m) return sendJson(res, { err: 'bad base' }, 400);
  const [, key, b64, tail] = m;
  let baseUrl;
  try {
    const base = Buffer.from(b64, 'base64url').toString('utf8');
    baseUrl = normalizeUpstreamUrl(base);
  } catch {
    return sendJson(res, { err: 'bad base' }, 400);
  }
  if (!isAllowedProxyHost(baseUrl.hostname)) return sendJson(res, { err: 'host not allowed' }, 403);

  const target = baseUrl.toString().replace(/\/?$/, '/') + tail + url.search;
  try {
    const sess = dashSessions.get(key);
    const file = await fetchSourceToCache(key, target, sess?.abortController?.signal);
    return serveLocalFile(req, res, file, 'application/octet-stream', 'public, max-age=300');
  } catch (err) {
    if (err?.name !== 'AbortError') console.warn('[dashbase] failed:', err.message);
    if (!res.headersSent) {
      res.writeHead(502, { 'content-type': 'text/plain', 'access-control-allow-origin': '*' });
    }
    return res.end('bad gateway');
  }
}

function cleanupDashSessions() {
  const now = Date.now();
  for (const [key, s] of [...dashSessions]) {
    const last = s.lastAccess || s.startedAt || now;
    if (s.process && s.process.exitCode === null) {
      if (now - last > DASH_IDLE_TIMEOUT_MS) {
        s.aborted = true;
        try {
          s.abortController?.abort();
        } catch {
          // ignore
        }
        try {
          s.process.kill('SIGKILL');
        } catch {
          // ignore
        }
        dashSessions.delete(key);
        try {
          fs.rmSync(s.dir, { recursive: true, force: true });
        } catch {
          // ignore
        }
        console.log(`[dash] ${key} idle timeout`);
      }
    } else if (s.status === 'complete') {
      if (now - last > DASH_SESSION_TTL_MS) {
        dashSessions.delete(key);
        try {
          fs.rmSync(s.dir, { recursive: true, force: true });
        } catch {
          // ignore
        }
        console.log(`[dash] ${key} cache expired`);
      }
    } else if (s.status === 'failed') {
      if (now - last > DASH_IDLE_TIMEOUT_MS) {
        dashSessions.delete(key);
        try {
          fs.rmSync(s.dir, { recursive: true, force: true });
        } catch {
          // ignore
        }
      }
    }
  }
}

function killDashSessions() {
  for (const s of dashSessions.values()) {
    s.aborted = true;
    try {
      s.abortController?.abort();
    } catch {
      // ignore
    }
    if (s.process && s.process.exitCode === null) {
      try {
        s.process.kill('SIGKILL');
      } catch {
        // ignore
      }
    }
  }
}

function landingPage(manifestUrl) {
  return `<!doctype html>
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
    code { color:#9be7a1; }
    a.btn { color:#fff; text-decoration:none; text-align:center; font-weight:600; background:#b91d47; border-color:#b91d47; }
    a.btn:hover { filter:brightness(1.08); }
    .muted { font-size:13px; color:#7c808a; }
  </style>
</head>
<body>
  <div class="wrap">
    <h1>Zetflix → Stremio</h1>
    <p>Аддон для просмотра фильмов и сериалов Zetflix в Stremio.</p>
    <a class="btn" href="stremio://${manifestUrl.replace(/^https?:\/\//, '')}">Установить в Stremio</a>
    <p>Или вставьте ссылку на манифест вручную (Stremio → Addons → Install from URL):</p>
    <code>${manifestUrl}</code>
    <p class="muted">Этот сервер должен быть доступен с устройства, где запущен Stremio. Потоки отдаются напрямую с CDN источника.</p>
  </div>
</body>
</html>`;
}

async function handle(req, res) {
  if (req.method === 'OPTIONS') {
    res.writeHead(204, {
      'access-control-allow-origin': '*',
      'access-control-allow-methods': 'GET, OPTIONS',
      'access-control-allow-headers': '*',
    });
    return res.end();
  }
  const url = new URL(req.url, `http://${req.headers.host || 'localhost'}`);
  const pathname = url.pathname;

  // Stremio's player detects HLS by sending HEAD and checking content-type.
  // It must be exactly "application/vnd.apple.mpegurl" so it chooses hls.js
  // (instead of falling back to WebKit's native HLS loader).
  if (req.method === 'HEAD' && (pathname === '/hls' || pathname === '/dash-hls')) {
    console.log(
      `[req] HEAD ${pathname} origin=${req.headers.origin || '-'} ua=${(req.headers['user-agent'] || '').slice(0, 48)}`,
    );
    res.writeHead(200, {
      'content-type': 'application/vnd.apple.mpegurl',
      'access-control-allow-origin': '*',
      'access-control-allow-headers': '*',
      'cache-control': 'no-cache',
    });
    return res.end();
  }
  if (req.method !== 'GET') {
    return sendJson(res, { err: 'method not allowed' }, 405);
  }

  if (
    pathname === '/' ||
    pathname === '/manifest.json' ||
    pathname.startsWith('/catalog/') ||
    pathname.startsWith('/meta/') ||
    pathname.startsWith('/stream/')
  ) {
    console.log(`[req] ${req.method} ${pathname}${url.search}`);
  }

  const safeDecode = (value) => {
    try {
      return decodeURIComponent(value);
    } catch {
      return value;
    }
  };

  if (pathname === '/' || pathname === '/index.html') {
    const proto = req.headers['x-forwarded-proto'] || 'http';
    const manifestUrl = `${proto}://${req.headers.host || `localhost:${PORT}`}/manifest.json`;
    return sendHtml(res, landingPage(manifestUrl));
  }

  if (pathname === '/health') {
    return sendJson(res, { ok: true });
  }

  if (pathname === '/manifest.json') {
    return sendJson(res, MANIFEST);
  }

  if (pathname === '/hls') {
    return serveHlsProxy(req, res, url);
  }

  if (pathname === '/dash-hls') {
    return serveDashMaster(req, res, url);
  }

  if (pathname.startsWith('/dash-hls/')) {
    return serveDashFile(req, res, pathname);
  }

  if (pathname.startsWith('/dashbase/')) {
    return serveDashBase(req, res, url, pathname);
  }

  // /catalog/:type/:id.json  or  /catalog/:type/:id/:extra.json
  const catMatch = pathname.match(/^\/catalog\/(movie|series)\/([^/]+?)(?:\/(.+?))?\.json$/);
  if (catMatch) {
    const [, type, rawId, extraRaw] = catMatch;
    const id = safeDecode(rawId);
    const extra = parseExtra(extraRaw, url.searchParams);
    const search = typeof extra.search === 'string' ? extra.search.trim() : '';
    const skip = Number.parseInt(extra.skip || '0', 10) || 0;
    try {
      let items;
      if (id === 'zf_search') {
        items = await getCatalog({ type, search, skip });
      } else if (id === 'zf_films' && type === 'movie') {
        items = await getCatalog({ type: 'movie', skip });
      } else if (id === 'zf_series' && type === 'series') {
        items = await getCatalog({ type: 'series', skip });
      } else {
        items = [];
      }
      return sendJson(res, { metas: items });
    } catch (err) {
      console.warn(`[catalog] ${type}/${id} failed:`, err.message);
      return sendJson(res, { metas: [] });
    }
  }

  // /meta/:type/:id.json
  const metaMatch = pathname.match(/^\/meta\/(movie|series)\/([^/]+?)\.json$/);
  if (metaMatch) {
    const [, type, rawId] = metaMatch;
    const id = safeDecode(rawId);
    try {
      const meta = await getMeta({ type, id });
      if (!meta) return sendJson(res, { meta: null }, 404);
      return sendJson(res, { meta });
    } catch (err) {
      console.warn(`[meta] ${type}/${id} failed:`, err.message);
      return sendJson(res, { meta: null }, 404);
    }
  }

  // /stream/:type/:id.json
  const streamMatch = pathname.match(/^\/stream\/(movie|series)\/([^/]+?)\.json$/);
  if (streamMatch) {
    const [, type, rawId] = streamMatch;
    const id = safeDecode(rawId);
    try {
      const proto = req.headers['x-forwarded-proto'] || 'http';
      const host = req.headers['x-forwarded-host'] || req.headers.host || `localhost:${PORT}`;
      const streams = await getStreams({ type, id, publicBase: `${proto}://${host}` });
      return sendJson(res, { streams });
    } catch (err) {
      console.warn(`[stream] ${type}/${id} failed:`, err.message);
      return sendJson(res, { streams: [] });
    }
  }

  return sendJson(res, { err: 'not found' }, 404);
}

const server = http.createServer((req, res) => {
  handle(req, res).catch((err) => {
    console.error('[server] unhandled error:', err);
    if (!res.headersSent) sendJson(res, { err: 'internal error' }, 500);
    else res.end();
  });
});

initDashCache();

const dashCleanupTimer = setInterval(cleanupDashSessions, DASH_CLEANUP_INTERVAL_MS);
dashCleanupTimer.unref?.();

process.on('exit', killDashSessions);
for (const sig of ['SIGINT', 'SIGTERM']) {
  process.on(sig, () => {
    killDashSessions();
    process.exit(0);
  });
}

server.listen(PORT, HOST, () => {
  console.log(`Zetflix Stremio addon listening on http://localhost:${PORT}`);
  console.log(`Manifest: http://localhost:${PORT}/manifest.json`);
});
