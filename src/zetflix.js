// Zetflix scraper + stream resolver.
//
// Reverse-engineered from the official Android app (ru.hopekalur.zflix v1.0.1):
//   - Site is a DLE (DataLife Engine) catalog with a rotating domain.
//   - Search: POST {base}index.php do=search&subaction=search&story=<query>
//   - Lists:  {base}filmy/ , {base}serialis/ , pagination {base}<list>/page/<n>/
//   - Detail page contains an iframe like //api.datavex.ws/embed/movie/<id>
//   - Embed page contains a JS object:
//       seasons: [{ season, blocked, episodes: [{ episode, title, hls, ... }] }]
//     or for movies:
//       source: { dash: "...", hls: "..." }
//   - The HLS URL is directly playable (CORS *), no cookies/auth needed.

import fs from 'node:fs';
import * as cheerio from 'cheerio';

/** Locate ffmpeg: env override, then Stremio's bundled binary, then common paths. */
export function findFfmpeg() {
  const candidates = [
    process.env.ZF_FFMPEG,
    '/Applications/Stremio.app/Contents/MacOS/ffmpeg',
    '/opt/homebrew/bin/ffmpeg',
    '/usr/local/bin/ffmpeg',
  ];
  for (const c of candidates) {
    if (c && fs.existsSync(c)) return c;
  }
  return null;
}

export const USER_AGENT =
  'Mozilla/5.0 (Linux; Android 13; Redmi Note 10 Pro) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Mobile Safari/537.36';

const PAGE_TTL = 5 * 60 * 1000;
const EMBED_TTL = 3 * 60 * 1000;
const cache = new Map();

function cacheGet(key) {
  const hit = cache.get(key);
  if (!hit) return null;
  if (hit.exp <= Date.now()) {
    cache.delete(key);
    return null;
  }
  return hit.value;
}

function cacheSet(key, value, ttl = PAGE_TTL) {
  cache.set(key, { value, exp: Date.now() + ttl });
  // Keep the cache bounded.
  if (cache.size > 300) {
    const now = Date.now();
    for (const [k, v] of cache) if (v.exp <= now) cache.delete(k);
    while (cache.size > 300) cache.delete(cache.keys().next().value);
  }
}

// ---------------------------------------------------------------------------
// Domain rotation
// ---------------------------------------------------------------------------

const TZ = process.env.ZETFLIX_TZ || 'Europe/Moscow';

export function datedBase(offsetDays = 0, now = Date.now()) {
  const d = new Date(now + offsetDays * 86400000);
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone: TZ,
    day: 'numeric',
    month: 'short',
  }).formatToParts(d);
  const day = parts.find((p) => p.type === 'day')?.value;
  const month = parts.find((p) => p.type === 'month')?.value?.toLowerCase();
  return `https://${day}${month}.zet-flix.online/`;
}

let activeBase = (process.env.ZETFLIX_BASE || 'https://zetflix.run/').replace(/\/?$/, '/');

export function candidateBases() {
  const list = [
    activeBase,
    'https://zetflix.run/',
    ... [0, -1, 1, -2, 2, 3].map((o) => datedBase(o)),
    'https://zetflix.online/',
    'https://zet-flix.online/',
    'https://go.zet-flix.online/',
    'https://www.zetflix-hd.run/',
  ];
  const seen = new Set();
  const out = [];
  for (const b of list) {
    if (!b) continue;
    const norm = b.replace(/\/?$/, '/');
    const key = norm.toLowerCase();
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(norm);
  }
  return out;
}

// ---------------------------------------------------------------------------
// Fetch helpers
// ---------------------------------------------------------------------------

async function rawFetch(url, { method = 'GET', headers = {}, body, timeout = 18000 } = {}) {
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), timeout);
  try {
    return await fetch(url, {
      method,
      body,
      redirect: 'follow',
      signal: ctrl.signal,
      headers: { 'user-agent': USER_AGENT, ...headers },
    });
  } finally {
    clearTimeout(timer);
  }
}

function looksLike404(html) {
  if (!html || html.length < 200) return true;
  return /<title>\s*404\s+Not\s+Found\s*<\/title>/i.test(html);
}

/**
 * Fetch a path on the first mirror that serves it. The path is independent of
 * the rotating domain, so we try the active base first and fall back to the
 * rest of the candidate list.
 *
 * @returns {Promise<{url: string, html: string, base: string}>}
 */
export async function fetchPage(relPath, { referer, cacheTtl = PAGE_TTL } = {}) {
  const rel = '/' + String(relPath || '/').replace(/^\/+/, '');
  const cacheKey = `page:${rel}`;
  const cached = cacheGet(cacheKey);
  if (cached) return { ...cached, cached: true };

  let lastErr = null;
  for (const base of candidateBases()) {
    const url = new URL(rel.replace(/^\/+/, ''), base).toString();
    try {
      const res = await rawFetch(url, {
        headers: { referer: referer || base, 'accept-language': 'ru,en;q=0.8' },
      });
      if (res.status === 404) continue;
      if (!res.ok) {
        lastErr = new Error(`HTTP ${res.status} for ${url}`);
        continue;
      }
      const html = await res.text();
      if (looksLike404(html)) continue;
      activeBase = base;
      const value = { url: res.url || url, html, base };
      cacheSet(cacheKey, value, cacheTtl);
      return value;
    } catch (err) {
      lastErr = err;
    }
  }
  throw lastErr || new Error(`Could not fetch ${rel} from any Zetflix mirror`);
}

async function fetchEmbed(iframeUrl, referrer) {
  const cacheKey = `embed:${iframeUrl}`;
  const cached = cacheGet(cacheKey);
  if (cached) return cached;

  const candidates = [iframeUrl];
  try {
    const u = new URL(iframeUrl);
    if (u.pathname.includes('/embed/')) {
      for (const host of ['api.datavex.ws', 'api.ortified.ws', 'api.corevia.ws', 'api.nextembed.ws']) {
        if (u.hostname !== host) {
          const alt = new URL(iframeUrl);
          alt.hostname = host;
          candidates.push(alt.toString());
        }
      }
    }
  } catch {
    // ignore
  }

  let lastErr = null;
  for (const url of candidates) {
    try {
      // The player requires the referrer to be the detail page (the app uses
      // the embed host, but the detail page works as well and mirrors real use).
      const res = await rawFetch(url, {
        headers: { referer: referrer || new URL(url).origin + '/', accept: '*/*' },
        timeout: 20000,
      });
      if (!res.ok) {
        lastErr = new Error(`HTTP ${res.status} for embed ${url}`);
        continue;
      }
      const html = await res.text();
      if (!html || html.length < 500) {
        lastErr = new Error(`Empty embed page ${url}`);
        continue;
      }
      cacheSet(cacheKey, html, EMBED_TTL);
      return html;
    } catch (err) {
      lastErr = err;
    }
  }
  throw lastErr || new Error('Could not fetch player embed');
}

// ---------------------------------------------------------------------------
// Parsing helpers
// ---------------------------------------------------------------------------

function cleanText(value) {
  return String(value || '')
    .replace(/\u00a0/g, ' ')
    .replace(/\s+/g, ' ')
    .trim();
}

function absUrl(href, base) {
  if (!href) return null;
  try {
    return new URL(href, base).toString();
  } catch {
    return null;
  }
}

function normalizeImage(src, pageUrl) {
  const abs = absUrl(src, pageUrl);
  if (!abs) return null;
  try {
    const u = new URL(abs);
    if (u.hostname.endsWith('zet-flix.online') && u.pathname.startsWith('/uploads/')) {
      return `https://zetimage.net${u.pathname}${u.search}`;
    }
  } catch {
    // ignore
  }
  return abs;
}

function isDetailUrl(href, pageUrl) {
  if (!href || !/^https?:/i.test(href)) return href?.startsWith('/') ? isDetailUrl(absUrl(href, pageUrl), pageUrl) : false;
  try {
    const u = new URL(href, pageUrl);
    const p = u.pathname;
    if (p === '/' || p.endsWith('/film/')) return false;
    if (/\/(page|xfsearch|search|uploads|templates|engine)\//.test(p)) return false;
    if (p.endsWith('.html')) return true;
    const segs = p.split('/').filter(Boolean);
    return segs.length >= 2;
  } catch {
    return false;
  }
}

function encodePathId(pathname) {
  const clean = pathname.replace(/^\/+/, '');
  return 'zf:' + Buffer.from(clean, 'utf8').toString('base64url');
}

export function decodeId(id) {
  if (!id || !id.startsWith('zf:')) return null;
  const m = String(id).match(/^zf:([A-Za-z0-9_-]+)(?::s(\d+):e(\d+))?$/);
  if (!m) return null;
  let pathname;
  try {
    pathname = Buffer.from(m[1], 'base64url').toString('utf8');
  } catch {
    return null;
  }
  if (!pathname) return null;
  return {
    source: 'zf',
    path: '/' + pathname.replace(/^\/+/, ''),
    baseId: `zf:${m[1]}`,
    season: m[2] != null ? Number(m[2]) : null,
    episode: m[3] != null ? Number(m[3]) : null,
  };
}

/**
 * Parse an addon request id. Two forms are supported:
 *   zf:<base64url(path)>[:s<season>:e<episode>]  — our own catalog items
 *   tt<imdb>[:<season>:<episode>]                — normal Stremio/Cinemeta items
 */
export function parseVideoId(id) {
  const zf = decodeId(id);
  if (zf) return zf;
  const m = String(id || '').match(/^(tt\d+)(?::(\d+):(\d+))?$/);
  if (!m) return null;
  return {
    source: 'tt',
    imdbId: m[1],
    baseId: m[1],
    path: null,
    season: m[2] != null ? Number(m[2]) : null,
    episode: m[3] != null ? Number(m[3]) : null,
  };
}

function inferKind(text, pathname) {
  const hay = `${text} ${pathname}`;
  if (/сезон|серия|сериал/i.test(hay)) return 'series';
  if (/(?:-zs\.|serial|dorama)/i.test(pathname)) return 'series';
  return 'movie';
}

export function parseCards(html, pageUrl, { defaultKind = null } = {}) {
  const $ = cheerio.load(html);
  const items = [];
  const seen = new Set();

  const push = (article, linkEl) => {
    let href = null;
    let img = null;
    let title = '';

    if (article) {
      const a = article.find('h2 a[href], a.card__img[href], a[href]').first();
      href = a.attr('href');
      img = article.find('img').first();
      title =
        cleanText(img?.attr('alt')) ||
        cleanText(article.find('h2 a, .card__title').first().text()) ||
        cleanText(article.attr('title'));
    } else if (linkEl) {
      href = linkEl.attr('href');
      img = linkEl.find('img').first();
      title =
        cleanText(img?.attr('alt')) ||
        cleanText(linkEl.attr('title')) ||
        cleanText(linkEl.find('h2, .card__title').first().text());
    }

    const url = absUrl(href, pageUrl);
    if (!url || !isDetailUrl(url, pageUrl)) return;

    let u;
    try {
      u = new URL(url);
    } catch {
      return;
    }
    const pathname = u.pathname;
    if (seen.has(pathname)) return;
    if (title.length < 2) return;

    const rawImg =
      img?.attr('data-src') || img?.attr('data-lazy-src') || img?.attr('src') || '';
    const poster = /^data:/i.test(rawImg) ? null : normalizeImage(rawImg, pageUrl);

    let year = null;
    if (article) {
      const text = cleanText(article.text());
      const m = text.match(/(?:Год\s+выпуска|Год|Годы)[^\d]{0,20}(\d{4})/i);
      if (m) year = Number(m[1]);
    }
    if (!year) {
      const m = title.match(/\((\d{4})\)/);
      if (m) year = Number(m[1]);
    }

    const kind = defaultKind || inferKind(`${title} ${article ? article.text() : ''}`, pathname);
    seen.add(pathname);
    items.push({
      id: encodePathId(pathname),
      type: kind,
      name: title,
      poster,
      posterShape: 'poster',
      ...(year ? { year } : {}),
    });
  };

  const cards = $('article.card');
  if (cards.length) {
    cards.each((_, el) => push($(el), null));
  } else {
    let root = null;
    for (const sel of ['#dle-content', 'main', '.main-content', '.content']) {
      const r = $(sel).first();
      if (r.length) {
        root = r;
        break;
      }
    }
    if (!root) root = $('body');
    root
      .find('a[href]')
      .filter((_, el) => $(el).find('img').length > 0)
      .each((_, el) => push(null, $(el)));
  }
  return items;
}

export function parseDetail(html, pageUrl, type) {
  const $ = cheerio.load(html);
  let title =
    cleanText($('meta[property="og:title"]').attr('content')) ||
    cleanText($('h1').first().text()) ||
    cleanText($('title').text());

  // "Декстер: Воскрешение (сериал, 1,2 сезон) смотреть онлайн ..." -> "Декстер: Воскрешение"
  title = title
    .replace(/\s*\([^)]*(?:сериал|фильм|мультфильм|сезон|серии)[^)]*\).*$/i, '')
    .replace(/\s*смотреть онлайн.*$/i, '')
    .trim() || title;

  const poster = normalizeImage(
    $('meta[property="og:image"]').attr('content') ||
      $('meta[name="twitter:image"]').attr('content'),
    pageUrl,
  );

  let description =
    cleanText($('meta[name="description"]').attr('content')) ||
    cleanText($('meta[property="og:description"]').attr('content')) ||
    '';

  let year = null;
  const yearLink = $('a[href*="/xfsearch/year/"]').first().text();
  const ym = cleanText(yearLink).match(/(\d{4})/);
  if (ym) year = Number(ym[1]);
  if (!year) {
    const text = cleanText($('.pmovie__info, .movie-info, body').text());
    const m = text.match(/(?:Год\s+выпуска|Год|Годы)[^\d]{0,20}(\d{4})/i);
    if (m) year = Number(m[1]);
  }
  if (!year) {
    const m = $('title').text().match(/\((\d{4})\)/);
    if (m) year = Number(m[1]);
  }

  const genres = [];
  $('a[href*="/xfsearch/janre/"]').each((_, el) => {
    const g = cleanText($(el).text());
    if (g && !genres.includes(g)) genres.push(g);
  });

  return { title, poster, description, year, genres, type };
}

function extractBalanced(source, marker, openChar, closeChar) {
  const markerIdx = source.indexOf(marker);
  if (markerIdx < 0) return null;
  const start = source.indexOf(openChar, markerIdx + marker.length);
  if (start < 0) return null;
  let depth = 0;
  let inStr = false;
  let escaped = false;
  for (let i = start; i < source.length; i++) {
    const ch = source[i];
    if (inStr) {
      if (escaped) escaped = false;
      else if (ch === '\\') escaped = true;
      else if (ch === '"') inStr = false;
    } else if (ch === '"') {
      inStr = true;
    } else if (ch === openChar) {
      depth++;
    } else if (ch === closeChar) {
      depth--;
      if (depth === 0) return source.slice(start, i + 1);
    }
  }
  return null;
}

export function parseEmbed(html) {
  let seasons = null;
  const seasonsRaw = extractBalanced(html, 'seasons:', '[', ']');
  if (seasonsRaw) {
    try {
      const arr = JSON.parse(seasonsRaw);
      if (Array.isArray(arr)) {
        seasons = arr
          .filter((s) => s && !s.blocked)
          .map((s) => ({
            season: Number(s.season) || 0,
            episodes: (Array.isArray(s.episodes) ? s.episodes : [])
              .map((e, i) => {
                const url = (v) => (typeof v === 'string' && /^https?:/i.test(v) ? v : null);
                return {
                  episode: Number(e.episode) || i + 1,
                  title: cleanText(e.title) || '',
                  hls: url(e.hls),
                  dash: url(e.dash) || url(e.dasha),
                  duration: Number(e.duration) || 0,
                  sourceId: e.id ?? null,
                  audio: e.audio ?? null,
                };
              })
              .filter((e) => e.hls || e.dash),
          }))
          .filter((s) => s.episodes.length > 0)
          .sort((a, b) => a.season - b.season);
      }
    } catch {
      seasons = null;
    }
  }

  let movieHls = null;
  let movieDash = null;
  let movieAudio = null;
  const sourceRaw = extractBalanced(html, 'source:', '{', '}');
  if (sourceRaw) {
    const m = sourceRaw.match(/\bhls\s*:\s*"([^"]+)"/);
    if (m && /^https?:/i.test(m[1])) movieHls = m[1];
    const dm = sourceRaw.match(/\bdash\s*:\s*"([^"]+)"/);
    if (dm && /^https?:/i.test(dm[1])) movieDash = dm[1];
    const dam = sourceRaw.match(/\bdasha\s*:\s*"([^"]+)"/);
    if (!movieDash && dam && /^https?:/i.test(dam[1])) movieDash = dam[1];
  }
  if (!movieHls) {
    const m = html.match(/\bhls\s*:\s*"(https?:\/\/[^"]+)"/);
    if (m) movieHls = m[1];
  }
  if (!movieDash) {
    const m = html.match(/\bdash\s*:\s*"(https?:\/\/[^"]+)"/);
    if (m) movieDash = m[1];
  }

  const audioRaw =
    (sourceRaw && extractBalanced(sourceRaw, 'audio:', '{', '}')) ||
    extractBalanced(html, 'audio:', '{', '}');
  if (audioRaw) {
    try {
      const parsed = JSON.parse(audioRaw);
      if (parsed && Array.isArray(parsed.names)) movieAudio = parsed;
    } catch {
      // ignore
    }
  }

  return { seasons, movieHls, movieDash, movieAudio };
}

export function findEmbedUrl(html, pageUrl) {
  const $ = cheerio.load(html);
  let found = null;
  $('iframe[src]').each((_, el) => {
    if (found) return;
    const abs = absUrl($(el).attr('src'), pageUrl);
    if (!abs) return;
    try {
      const u = new URL(abs);
      if (/\/embed\//i.test(u.pathname)) {
        found = abs;
      }
    } catch {
      // ignore
    }
  });
  return found;
}

// ---------------------------------------------------------------------------
// High-level API used by the addon
// ---------------------------------------------------------------------------

export async function searchZetflix(query) {
  const q = cleanText(query);
  if (!q) return [];
  const cacheKey = `search:${q.toLowerCase()}`;
  const cached = cacheGet(cacheKey);
  if (cached) return cached;

  let lastErr = null;
  for (const base of candidateBases()) {
    try {
      const res = await rawFetch(new URL('index.php', base).toString(), {
        method: 'POST',
        headers: {
          'content-type': 'application/x-www-form-urlencoded',
          referer: base,
          'accept-language': 'ru,en;q=0.8',
        },
        body: new URLSearchParams({ do: 'search', subaction: 'search', story: q }).toString(),
        timeout: 20000,
      });
      if (!res.ok) {
        lastErr = new Error(`HTTP ${res.status} for search on ${base}`);
        continue;
      }
      const html = await res.text();
      if (looksLike404(html)) continue;
      activeBase = base;
      const pageUrl = res.url || new URL('index.php', base).toString();
      const items = parseCards(html, pageUrl, {});
      cacheSet(cacheKey, items, EMBED_TTL);
      return items;
    } catch (err) {
      lastErr = err;
    }
  }
  if (lastErr) console.warn('[zetflix] search failed:', lastErr.message);
  return [];
}

export async function getCatalog({ type, search, skip = 0 }) {
  const kind = type === 'series' ? 'series' : 'movie';

  if (search) {
    const all = await searchZetflix(search);
    return all.filter((item) => item.type === kind);
  }

  const perPage = 12;
  const page = Math.max(1, Math.floor(Number(skip || 0) / perPage) + 1);
  const listPath = kind === 'movie' ? '/filmy/' : '/serialis/';
  const relPath = page === 1 ? listPath : `${listPath.replace(/\/$/, '')}/page/${page}/`;
  const { url, html } = await fetchPage(relPath);
  return parseCards(html, url, { defaultKind: kind });
}

export async function getMeta({ type, id }) {
  const parsed = decodeId(id);
  if (!parsed) return null;
  const kind = type === 'series' ? 'series' : 'movie';

  const detail = await fetchPage(parsed.path);
  const info = parseDetail(detail.html, detail.url, kind);
  const meta = {
    id: parsed.baseId,
    type: kind,
    name: info.title,
    poster: info.poster,
    background: info.poster,
    posterShape: 'poster',
    description: info.description,
    ...(info.year ? { year: info.year } : {}),
    ...(info.genres.length ? { genres: info.genres } : {}),
  };

  if (kind === 'series') {
    try {
      const embedUrl = findEmbedUrl(detail.html, detail.url);
      if (embedUrl) {
        const embedHtml = await fetchEmbed(embedUrl, detail.url);
        const { seasons } = parseEmbed(embedHtml);
        if (seasons && seasons.length) {
          const videos = [];
          for (const s of seasons) {
            for (const e of s.episodes) {
              videos.push({
                id: `${parsed.baseId}:s${s.season}:e${e.episode}`,
                title: e.title || `Сезон ${s.season} · Серия ${e.episode}`,
                season: s.season,
                episode: e.episode,
                thumbnail: info.poster || undefined,
              });
            }
          }
          videos.sort((a, b) => a.season - b.season || a.episode - b.episode);
          meta.videos = videos;
        }
      }
    } catch (err) {
      console.warn('[zetflix] could not load episodes for meta:', err.message);
    }
  }

  return meta;
}

function preferredAudioIndex(audio) {
  const forced = process.env.ZF_AUDIO_INDEX;
  if (forced != null && forced !== '' && Number.isFinite(Number(forced))) {
    return Math.max(0, Math.floor(Number(forced)));
  }
  const names = Array.isArray(audio?.names) ? audio.names : [];
  if (!names.length) return 0;
  const find = (re) => names.findIndex((n) => re.test(String(n || '')));
  // Prefer an explicitly labelled original track (Eng.Original, Оригинальный,
  // Jp.Original, ...), then an English track as a fallback.
  let idx = find(/original|оригинал/i);
  if (idx < 0) idx = find(/\b(eng|english|англ)/i);
  return idx >= 0 ? idx : 0;
}

function audioLabel(audio, index) {
  const names = Array.isArray(audio?.names) ? audio.names : [];
  return names[index] || '';
}

function normalizeTitle(value) {
  return cleanText(value)
    .toLowerCase()
    .replace(/ё/g, 'е')
    .replace(/[^\p{L}\p{Nd}]+/gu, ' ')
    .trim();
}

async function fetchCinemetaMeta(type, imdbId) {
  const key = `cinemeta:${type}:${imdbId}`;
  const cached = cacheGet(key);
  if (cached) return cached;
  const res = await rawFetch(`https://v3-cinemeta.strem.io/meta/${type}/${imdbId}.json`, {
    timeout: 15000,
  });
  if (!res.ok) throw new Error(`Cinemeta HTTP ${res.status}`);
  const json = await res.json();
  const meta = json?.meta || null;
  if (meta) cacheSet(key, meta, 30 * 60 * 1000);
  return meta;
}

async function findBestZetflixMatch(kind, title, year) {
  const variants = [];
  const add = (q) => {
    const v = cleanText(q);
    if (v.length >= 2 && !variants.includes(v)) variants.push(v);
  };
  add(title);
  add(title.replace(/[:：\-–—]/g, ' '));
  add(title.split(/[:：\-–—]/)[0]);

  const seen = new Map();
  for (const q of variants) {
    const results = await searchZetflix(q);
    for (const item of results) if (!seen.has(item.id)) seen.set(item.id, item);
    if (seen.size) break;
  }
  const all = [...seen.values()];
  if (!all.length) return null;

  const nq = normalizeTitle(title);
  const score = (item) => {
    const ni = normalizeTitle(item.name);
    let s = 0;
    if (item.type === kind) s += 100;
    if (ni === nq) s += 200;
    else if (ni.includes(nq) || nq.includes(ni)) s += 60;
    if (year && item.year) s += year === Number(item.year) ? 30 : -15;
    s += Math.max(0, 20 - all.indexOf(item));
    return s;
  };
  all.sort((a, b) => score(b) - score(a));
  return all[0];
}

// Resolve a normal Stremio/Cinemeta item (tt...) by looking up its title in
// Zetflix. This makes the addon show up on regular catalog pages, not just on
// items from its own catalogs.
async function getStreamsForImdb({ kind, parsed, publicBase }) {
  let cm;
  try {
    cm = await fetchCinemetaMeta(kind, parsed.imdbId);
  } catch (err) {
    console.warn('[zetflix] Cinemeta lookup failed:', err.message);
    return [];
  }
  const title = cleanText(cm?.name);
  if (!title) return [];
  const ym = String(cm?.year || cm?.releaseInfo || '').match(/(\d{4})/);
  const year = ym ? Number(ym[1]) : null;

  const match = await findBestZetflixMatch(kind, title, year);
  if (!match) {
    console.log(`[zetflix] no Zetflix match for ${parsed.imdbId} (${title})`);
    return [];
  }
  console.log(`[zetflix] ${parsed.imdbId} (${title}) -> ${match.name} (${match.id})`);

  if (kind === 'movie') {
    return getStreams({ type: 'movie', id: match.id, publicBase });
  }

  if (parsed.season == null || parsed.episode == null) return [];

  let siteMeta;
  try {
    siteMeta = await getMeta({ type: 'series', id: match.id });
  } catch (err) {
    console.warn('[zetflix] meta lookup for match failed:', err.message);
    return [];
  }
  const videos = (siteMeta?.videos || [])
    .slice()
    .sort((a, b) => a.season - b.season || a.episode - b.episode);
  if (!videos.length) return [];

  let video = videos.find((v) => v.season === parsed.season && v.episode === parsed.episode);
  if (!video) {
    // Fallback for mirrors that collapse seasons into one: map by absolute episode.
    const firstSeasonCount = videos.filter((v) => v.season === videos[0].season).length || 1;
    const idx = (parsed.season - 1) * firstSeasonCount + (parsed.episode - 1);
    if (idx >= 0 && idx < videos.length) video = videos[idx];
  }
  if (!video) {
    video =
      videos.find((v) => v.episode === parsed.episode) ||
      videos.find((v) => v.season === parsed.season) ||
      videos[0];
  }
  if (!video) return [];

  return getStreams({ type: 'series', id: video.id, publicBase });
}

export async function getStreams({ type, id, publicBase = '' }) {
  const parsed = parseVideoId(id);
  if (!parsed) return [];
  const kind = type === 'series' ? 'series' : 'movie';

  if (parsed.source === 'tt') {
    return getStreamsForImdb({ kind, parsed, publicBase });
  }

  const detail = await fetchPage(parsed.path);
  const embedUrl = findEmbedUrl(detail.html, detail.url);
  if (!embedUrl) {
    console.warn('[zetflix] no player iframe found at', detail.url);
    return [];
  }

  const embedHtml = await fetchEmbed(embedUrl, detail.url);
  const { seasons, movieHls, movieDash, movieAudio } = parseEmbed(embedHtml);

  let selected = null;
  if (parsed.season != null && parsed.episode != null) {
    const season = seasons?.find((s) => s.season === parsed.season);
    selected =
      season?.episodes.find((e) => e.episode === parsed.episode) ||
      (parsed.episode <= 0 ? season?.episodes[0] : null) ||
      null;
  }
  // Only fall back to the first episode when no specific episode was requested.
  if (!selected && seasons?.length && (parsed.season == null || parsed.episode == null)) {
    selected = seasons[0].episodes[0] || null;
  }

  let streamUrl = selected?.hls || null;
  let dashUrl = selected?.dash || null;
  let label = selected?.title || '';

  if (!selected && movieHls) {
    streamUrl = movieHls;
    label = kind === 'series' ? 'Первый доступный источник' : 'Фильм';
  }
  if (!dashUrl && movieDash) dashUrl = movieDash;

  if (!streamUrl && !dashUrl) return [];

  if (!label) {
    const info = parseDetail(detail.html, detail.url, kind);
    label = info.title || 'Zetflix';
  }

  const base = publicBase.replace(/\/$/, '');
  const ffmpegReady = Boolean(dashUrl && publicBase && findFfmpeg());
  const audioInfo = selected?.audio || movieAudio || null;
  const defaultAudio = preferredAudioIndex(audioInfo);
  const audioNames = Array.isArray(audioInfo?.names) ? audioInfo.names : [];

  // High quality: the DASH manifest carries the 1080p-class VP9/AV1 video and
  // is 5-10x the bitrate of the HLS ladder. Remux it to a single multi-audio
  // HLS stream with our local ffmpeg (video stream-copied, all audio tracks
  // transcoded to AAC). Stremio's player exposes the audio tracks as a picker.
  if (ffmpegReady) {
    const audiosParam = audioNames.length
      ? `&audios=${Buffer.from(JSON.stringify(audioNames), 'utf8').toString('base64url')}`
      : '';
    return [
      {
        name: 'Zetflix',
        title: `${label} · HQ`,
        url: `${base}/dash-hls?url=${encodeURIComponent(dashUrl)}&audio=${defaultAudio}${audiosParam}`,
        behaviorHints: { bingeGroup: 'zetflix-dash' },
      },
    ];
  }

  // Fallback only when the HQ remux is unavailable (no ffmpeg / no DASH URL).
  if (streamUrl) {
    const finalUrl = publicBase
      ? `${base}/hls?url=${encodeURIComponent(streamUrl)}`
      : normalizeUpstreamUrl(streamUrl).toString();
    return [
      {
        name: 'Zetflix',
        title: label,
        url: finalUrl,
        behaviorHints: { bingeGroup: 'zetflix' },
      },
    ];
  }

  return [];
}

/**
 * Rewrite the CDN's DNAME-only hosts to their canonical showvid.ws names.
 * @param {string} raw
 * @returns {URL}
 */
export function normalizeUpstreamUrl(raw) {
  const u = new URL(raw);
  if (u.hostname.toLowerCase().endsWith('.interkh.com')) {
    u.hostname = u.hostname.slice(0, -'.interkh.com'.length) + '.showvid.ws';
  }
  return u;
}

// Used by tests / diagnostics.
export function resetCache() {
  cache.clear();
}
