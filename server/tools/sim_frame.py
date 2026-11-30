"""A stand-in frame for testing the server: behaves like the firmware without a panel.

    python3 server/tools/sim_frame.py <id> <token> --url https://frames.example.com [--minutes 30]

Polls every 30 s with If-None-Match, downloads new pictures, checks size and SHA-256,
"draws" for 31 s, keeps 3 minutes between redraws, and reports the shown hash.
Prints one line per event, prefixed with the frame id and the time.
"""
import argparse
import hashlib
import json
import time
import urllib.error
import urllib.request

ap = argparse.ArgumentParser()
ap.add_argument("id")
ap.add_argument("token")
ap.add_argument("--url", required=True, help="the frames server, e.g. https://frames.example.com")
ap.add_argument("--minutes", type=float, default=30)
ap.add_argument("--draw-s", type=float, default=31)
a = ap.parse_args()


def log(msg):
    print(f"{time.strftime('%H:%M:%S')} {a.id:8} {msg}", flush=True)


def req(path_or_url, data=None, etag=None):
    url = path_or_url if path_or_url.startswith("http") else a.url + path_or_url
    r = urllib.request.Request(url, data=data, method="POST" if data is not None else "GET")
    r.add_header("Authorization", "Bearer " + a.token)
    r.add_header("User-Agent", "sim-frame/1")
    if data is not None:
        r.add_header("Content-Type", "application/json")
    if etag:
        r.add_header("If-None-Match", etag)
    try:
        with urllib.request.urlopen(r, timeout=20) as resp:
            return resp.status, resp.headers, resp.read()
    except urllib.error.HTTPError as e:
        return e.code, e.headers, e.read()


shown, etag, last_draw, backoff = "", None, 0.0, 30
end = time.time() + a.minutes * 60
while time.time() < end:
    try:
        code, headers, body = req(f"/v1/frame/{a.id}/state", etag=etag)
    except Exception as e:  # network down, server down
        backoff = min(backoff * 2, 900)
        log(f"poll failed ({e.__class__.__name__}), retry in {backoff}s")
        time.sleep(backoff)
        continue
    backoff = 30
    if code in (304, 204):
        time.sleep(30)
        continue
    if code != 200:
        log(f"state HTTP {code}")
        time.sleep(30)
        continue
    st = json.loads(body)
    h = st.get("hash", "")
    if h and h != shown:
        wait = 180 - (time.time() - last_draw)
        if last_draw and wait > 0:
            log(f"new picture {h} waits {wait:.0f}s (3 min between redraws)")
        else:
            c2, _, img = req(st["image_url"])
            ok = c2 == 200 and len(img) == 192000 and hashlib.sha256(img).hexdigest() == st["sha256"]
            if not ok:
                log(f"image refused: HTTP {c2}, {len(img)} bytes")
            else:
                log(f"drawing {h}")
                time.sleep(a.draw_s)
                shown, etag, last_draw = h, headers.get("ETag"), time.time()
                rep = json.dumps({"shown_hash": shown, "rssi": -55, "fw": "sim", "uptime_s": int(time.time()) % 100000,
                                  "free_heap": 0, "free_psram": 0, "last_error": ""}).encode()
                rc, _, _ = req(f"/v1/frame/{a.id}/report", data=rep)
                log(f"shows {h} (report HTTP {rc})")
    elif h == shown:
        etag = headers.get("ETag")
    time.sleep(st.get("poll_s", 30))
log("done")
