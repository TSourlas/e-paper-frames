# Frames server

Runs on a Raspberry Pi. It decides what the e-ink frames show and renders everything to
the panel's 800x480 six-ink buffer; the frames only download and draw.

```
frames ──https──> frames.example.com ──Cloudflare tunnel──> 127.0.0.1:8470   frame API
you ──Tailscale──> http://<the Pi's Tailscale IP>:8471                         admin site
```

| Unit | What | Limits |
|---|---|---|
| `frames.service` | server: API, admin, renderer for photos and text, backups | Nice 10, CPU weight 20, Go heap soft limit 180 MB, OOM score +300 |
| `frames-render.service` | headless Chromium for HTML, one page at a time | Nice 15, 1.5 cores, killed above 900 MB or 30 s, OOM score +800 |
| `einkcontrol-tunnel.service` | cloudflared, only `/v1/` to 127.0.0.1:8470 | OOM score +300 |

Raspberry Pi OS boots with `cgroup_disable=memory`, so the `MemoryMax` lines in the units are
not enforced; the limits above are enforced by the programs themselves. Turning the memory
controller on needs `cgroup_enable=memory` in `/boot/firmware/cmdline.txt` and a reboot.

Files on the Pi: code `/opt/frames/bin/frames`, data `/var/lib/frames` (database, originals,
render cache, firmware, backups), settings `/etc/frames/frames.env` (0600, has the admin
password), tunnel `/etc/frames/cloudflared.yml` and `tunnel.json`.

## Deploy or update

From the Mac, in the repo. Once: copy `server/deploy/site.env.example` to `site.env` (gitignored)
and fill in the Pi's ssh address and key, the public hostname and the Cloudflare tunnel ID. Then:

```
server/deploy/deploy.sh
```

It builds for linux/arm64, copies the binary and units, keeps the previous binary as
`frames.prev`, and restarts only `frames` and `frames-render`. The first run also created the
`frames` user, the folders and the settings (with a random admin password, printed once).

## Roll back

```
ssh <the Pi> sudo /opt/frames/rollback.sh
```

Swaps `frames.prev` back in and restarts the two units. The database is not touched; schema
changes are additive.

## Frames

A new frame joins by itself: after its Wi-Fi setup it makes its own token and asks to join; it
appears on the Overview and is served once accepted there. The server keeps only a hash of
each token.

By hand instead (prints a token once):

```
sudo -u frames /opt/frames/bin/frames add-frame <id> <name>
```

then on the frame (USB serial, or its log port on the local network):

```
provision <id> <token> https://frames.example.com
```

## Content

Admin site: Library (photos, messages, web pages), Slideshow & schedule, History, Firmware.
What a frame shows, in order: an override (with expiry), a schedule rule, a pinned item, the
slideshow. The slideshow position comes from the clock, so frames on one channel agree.
Quiet hours stop redraws. Frames redraw at most every 3 minutes.

Renders are cached by a hash of the content, its settings and `RendererVersion` in
`render.go`; bump that when a renderer changes so the frames pick it up.

## Backups

Every night at 03:30 into `/var/lib/frames/backups/<date>/`: `frames.db` (a consistent copy
made with `VACUUM INTO`) and hard links to the originals. 14 days are kept. They live on the
same SD card, so copy them off now and then:

```
rsync -a <the Pi>:/var/lib/frames/backups/ ~/frames-backups/
```

To restore: stop `frames`, copy a backup's `frames.db` over `/var/lib/frames/frames.db` and its
`originals/` into `/var/lib/frames/originals/`, start `frames`. The render cache rebuilds itself.

## Logs

```
journalctl -u frames -u frames-render -u einkcontrol-tunnel -f
```

The Pi's journal is volatile on purpose: it is gone after a reboot.

## Testing without a panel

`tools/sim_frame.py <id> <token>` behaves like a frame (polls, checks, "draws" for 31 s,
reports), for trying the server with frames that are not built yet.
