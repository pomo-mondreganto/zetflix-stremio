import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import path from 'node:path';
import os from 'node:os';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const root = path.resolve(__dirname, '..');
const PORT = Number(process.env.SMOKE_PORT || 7199);
const BASE = `http://127.0.0.1:${PORT}`;

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms));
}

async function waitForServer(timeoutMs = 8000) {
  const end = Date.now() + timeoutMs;
  while (Date.now() < end) {
    try {
      const res = await fetch(`${BASE}/manifest.json`);
      if (res.ok) return;
    } catch {
      // retry
    }
    await sleep(150);
  }
  throw new Error('server did not start');
}

async function getJson(pathname) {
  const res = await fetch(BASE + pathname);
  assert.equal(res.status, 200, `GET ${pathname} -> ${res.status}`);
  return res.json();
}

async function main() {
  const server = spawn(process.execPath, ['src/server.js'], {
    cwd: root,
    env: {
      ...process.env,
      PORT: String(PORT),
      HOST: '127.0.0.1',
      ZF_CACHE_ROOT: path.join(os.tmpdir(), 'zetflix-stremio-hls-test'),
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  server.stderr.on('data', (d) => process.stderr.write(`[server] ${d}`));

  try {
    await waitForServer();

    // 1. Manifest
    const manifest = await getJson('/manifest.json');
    assert.equal(manifest.id, 'org.zetflix.stremio');
    const resourceNames = manifest.resources.map((r) => (typeof r === 'string' ? r : r.name));
    for (const r of ['catalog', 'meta', 'stream']) assert.ok(resourceNames.includes(r));
    assert.ok(manifest.types.includes('movie') && manifest.types.includes('series'));
    assert.ok(manifest.idPrefixes.includes('zf:') && manifest.idPrefixes.includes('tt'));

    // 2. Movie catalog
    const films = await getJson('/catalog/movie/zf_films.json');
    assert.ok(films.metas.length > 0, 'expected movie catalog items');
    for (const m of films.metas) {
      assert.ok(m.id.startsWith('zf:'));
      assert.equal(m.type, 'movie');
      assert.ok(m.name);
    }

    // 3. Series search
    const search = await getJson(
      `/catalog/series/zf_search/${encodeURIComponent('search=Декстер')}.json`,
    );
    assert.ok(search.metas.length > 0, 'expected search results');
    const dexter = search.metas.find((m) => /декстер/i.test(m.name));
    assert.ok(dexter, 'expected Dexter in search results');

    // 4. Meta with episodes
    const { meta } = await getJson(`/meta/series/${dexter.id}.json`);
    assert.ok(meta.name);
    assert.ok(Array.isArray(meta.videos) && meta.videos.length > 0, 'expected episodes');
    const ep = meta.videos.find((v) => v.season === 2 && v.episode === 2) || meta.videos[0];

    // 5. Single HQ stream with multi-audio MPEG-TS HLS (mpv audio picker)
    const { streams } = await getJson(`/stream/series/${ep.id}.json`);
    assert.ok(streams.length > 0, 'expected a stream');
    const hq = streams.find((s) => s.url.includes('/dash-hls?url='));

    if (hq) {
      assert.equal(streams.length, 1, 'HQ is a single multi-audio stream');
      assert.match(hq.url, /[?&]audio=\d+/);
      assert.match(hq.url, /[?&]audios=/);
      assert.equal(hq.behaviorHints?.proxyHeaders, undefined, 'no proxyHeaders: triggers Stremio proxy');
      const headRes = await fetch(hq.url, { method: 'HEAD' });
      assert.equal(headRes.status, 200, 'HEAD stream probe should succeed');
      assert.equal(headRes.headers.get('content-type'), 'application/vnd.apple.mpegurl');
      const masterRes = await fetch(hq.url);
      assert.equal(masterRes.status, 200, 'HQ master should start');
      const master = await masterRes.text();
      assert.ok(master.startsWith('#EXTM3U'));
      assert.match(master, /#EXT-X-STREAM-INF:/);
      assert.match(master, /#EXT-X-MEDIA:TYPE=AUDIO/);
      const defaultAudioLine = master
        .split(/\r?\n/)
        .find((l) => l.startsWith('#EXT-X-MEDIA:TYPE=AUDIO') && /DEFAULT=YES/.test(l));
      assert.ok(defaultAudioLine, 'expected a DEFAULT=YES audio rendition');
      assert.match(defaultAudioLine, /Eng\.Original/);

      const videoPlaylistUrl = master.split(/\r?\n/).find((l) => l && !l.startsWith('#'));
      assert.ok(videoPlaylistUrl, 'expected an HQ video playlist URL');
      const playlistRes = await fetch(videoPlaylistUrl);
      assert.equal(playlistRes.status, 200);
      const playlist = await playlistRes.text();
      assert.match(playlist, /#EXTINF/);
      const segLine = playlist.split(/\r?\n/).find((l) => l && !l.startsWith('#'));
      assert.ok(segLine?.endsWith('.ts'), 'expected MPEG-TS segments');
      const segRes = await fetch(new URL(segLine, videoPlaylistUrl).toString());
      assert.equal(segRes.status, 200);
      assert.ok((await segRes.arrayBuffer()).byteLength > 0, 'expected HQ video segment bytes');

      const audioUri = /URI="([^"]+)"/.exec(defaultAudioLine)[1];
      const audioRes = await fetch(audioUri);
      assert.equal(audioRes.status, 200, 'default audio playlist should load');
      const audioPlaylist = await audioRes.text();
      assert.match(audioPlaylist, /#EXTINF/);
      const audioSeg = audioPlaylist.split(/\r?\n/).find((l) => l && !l.startsWith('#'));
      const audioSegRes = await fetch(new URL(audioSeg, audioUri).toString());
      assert.equal(audioSegRes.status, 200);
      assert.ok((await audioSegRes.arrayBuffer()).byteLength > 0, 'expected audio segment bytes');
    } else {
      const fallback = streams.find((s) => s.url.includes('/hls?url='));
      assert.ok(fallback, 'expected the HLS fallback when ffmpeg is unavailable');
      const fbMasterRes = await fetch(fallback.url);
      assert.equal(fbMasterRes.status, 200);
      assert.ok((await fbMasterRes.text()).startsWith('#EXTM3U'));
      console.log('NOTE: ffmpeg not found, skipping DASH->HLS check');
    }

    // 6. Normal Stremio/Cinemeta item (tt...) resolves by title search
    const viaCinemeta = await getJson('/stream/series/tt33043892:2:2.json');
    assert.ok(viaCinemeta.streams.length > 0, 'expected a stream for tt33043892:2:2');
    assert.match(viaCinemeta.streams[0].url, /\/(dash-hls|hls)\?url=/);
    assert.match(viaCinemeta.streams[0].title, /2 сезон/i);
    assert.match(viaCinemeta.streams[0].title, /2 серия/i);

    console.log('OK: manifest, catalog, search, meta, stream, DASH HQ multi-audio, tt... resolution');
  } finally {
    server.kill('SIGTERM');
  }
}

main().catch((err) => {
  console.error('SMOKE FAILED:', err);
  process.exit(1);
});
