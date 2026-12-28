#!/usr/bin/env python3
"""Live end-to-end smoke test for the Go daemon (no Node required)."""
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
BINARY = sys.argv[1] if len(sys.argv) > 1 else os.path.join(ROOT, "daemon", "zetflix-daemon")
PORT = int(os.environ.get("SMOKE_PORT", "7199"))
BASE = f"http://127.0.0.1:{PORT}"


def request(path, method="GET", headers=None, timeout=40):
    req = urllib.request.Request(BASE + path, method=method, headers=headers or {})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, dict(resp.headers), resp.read()
    except urllib.error.HTTPError as exc:
        return exc.code, dict(exc.headers), exc.read()


def get_json(path):
    status, _, body = request(path)
    assert status == 200, f"GET {path} -> {status}"
    return json.loads(body)


def main():
    assert os.path.exists(BINARY), f"binary not found: {BINARY}"
    cache = tempfile.mkdtemp(prefix="zetflix-go-smoke-")
    env = os.environ.copy()
    env.update({
        "PORT": str(PORT),
        "HOST": "127.0.0.1",
        "ZF_CACHE_ROOT": cache,
        "ZF_VIDEO_CODEC": "hevc",
        "ZF_VIDEO_BITRATE": "4M",
    })
    log = tempfile.NamedTemporaryFile(prefix="zetflix-go-smoke-", suffix=".log", delete=False)
    proc = subprocess.Popen([BINARY], cwd=ROOT, env=env, stdout=log, stderr=subprocess.STDOUT)
    try:
        deadline = time.time() + 8
        while time.time() < deadline:
            try:
                if request("/manifest.json", timeout=1)[0] == 200:
                    break
            except Exception:
                pass
            time.sleep(0.15)
        else:
            raise RuntimeError("server did not start")

        manifest = get_json("/manifest.json")
        assert manifest["id"] == "org.zetflix.stremio"
        resources = [r if isinstance(r, str) else r.get("name") for r in manifest["resources"]]
        assert all(r in resources for r in ("catalog", "meta", "stream"))
        assert "movie" in manifest["types"] and "series" in manifest["types"]
        assert "zf:" in manifest["idPrefixes"] and "tt" in manifest["idPrefixes"]

        films = get_json("/catalog/movie/zf_films.json")["metas"]
        assert films, "expected movie catalog items"
        assert all(m["id"].startswith("zf:") and m["type"] == "movie" and m["name"] for m in films)

        search = get_json("/catalog/series/zf_search/" + urllib.parse.quote("search=Декстер", safe="") + ".json")["metas"]
        assert search, "expected search results"
        dexter = next((m for m in search if re.search("декстер", m["name"], re.I)), None)
        assert dexter, "expected Dexter in search results"

        meta = get_json("/meta/series/" + dexter["id"] + ".json")["meta"]
        assert meta.get("name") and meta.get("videos"), "expected episodes"
        ep = next((v for v in meta["videos"] if v["season"] == 2 and v["episode"] == 2), meta["videos"][0])
        streams = get_json("/stream/series/" + ep["id"] + ".json")["streams"]
        assert streams, "expected a stream"
        hq = next((s for s in streams if "/dash-hls?url=" in s["url"]), None)
        if hq:
            assert len(streams) == 1, "HQ is a single multi-audio stream"
            assert re.search(r"[?&]audio=\d+", hq["url"])
            assert re.search(r"[?&]audios=", hq["url"])
            assert "proxyHeaders" not in (hq.get("behaviorHints") or {})
            status, headers, _ = request(hq["url"].replace(BASE, ""), method="HEAD")
            assert status == 200
            assert headers.get("Content-Type") == "application/vnd.apple.mpegurl"
            status, _, body = request(hq["url"].replace(BASE, ""))
            assert status == 200, f"master -> {status}"
            master = body.decode()
            assert master.startswith("#EXTM3U") and "#EXT-X-STREAM-INF:" in master
            assert "#EXT-X-MEDIA:TYPE=AUDIO" in master
            default_audio = next((l for l in master.splitlines() if l.startswith("#EXT-X-MEDIA:TYPE=AUDIO") and "DEFAULT=YES" in l), None)
            assert default_audio and "Eng.Original" in default_audio
            video_url = next(l for l in master.splitlines() if l and not l.startswith("#"))
            status, _, body = request(video_url.replace(BASE, ""))
            assert status == 200
            playlist = body.decode()
            assert "#EXTINF" in playlist
            seg_line = next(l for l in playlist.splitlines() if l and not l.startswith("#"))
            assert seg_line.endswith(".ts")
            status, _, body = request(video_url.rsplit("/", 1)[0].replace(BASE, "") + "/" + seg_line)
            assert status == 200 and len(body) > 0
            status, headers, body = request(
                video_url.rsplit("/", 1)[0].replace(BASE, "") + "/" + seg_line,
                headers={"Range": "bytes=0-99"},
            )
            assert status == 206 and len(body) == 100 and re.match(r"bytes 0-99/\d+$", headers.get("Content-Range", ""))
            audio_uri = re.search(r'URI="([^"]+)"', default_audio).group(1).replace(BASE, "")
            status, _, body = request(audio_uri)
            assert status == 200 and "#EXTINF" in body.decode()
        else:
            fallback = next((s for s in streams if "/hls?url=" in s["url"]), None)
            assert fallback, "expected the HLS fallback when ffmpeg is unavailable"
            status, _, body = request(fallback["url"].replace(BASE, ""))
            assert status == 200 and body.decode().startswith("#EXTM3U")

        via_tt = get_json("/stream/series/tt33043892:2:2.json")["streams"]
        assert via_tt, "expected a stream for tt33043892:2:2"
        assert re.search(r"/(dash-hls|hls)\?url=", via_tt[0]["url"])
        assert "2 сезон" in via_tt[0]["title"] and "2 серия" in via_tt[0]["title"]

        status, _, _ = request("/hls?url=https://example.com/x.m3u8")
        assert status == 403, "proxy host allowlist must reject unknown hosts"

        print("OK: manifest, catalog, search, meta, stream, HEAD, DASH multi-audio, Range, tt... resolution")
    finally:
        proc.send_signal(signal.SIGTERM)
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5)
        log.close()
        shutil.rmtree(cache, ignore_errors=True)
        os.unlink(log.name)


if __name__ == "__main__":
    main()
