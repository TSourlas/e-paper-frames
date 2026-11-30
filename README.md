# E-paper photo frames

**Wi-Fi photo frames on a 7.3" six-colour e-paper panel.** A thin printed sheet that leans back
and stands by itself, a battery that lasts months, and a small server on a Raspberry Pi that
decides what every frame shows. You drop a photo into a web page; the frames pick it up on their
own.

**[Print files](stl/)** · [Firmware](firmware/) · [Server](server/) ·
[Server setup](server/README.md) · [Parts to buy](#parts) · [Assembly](#assembly)

![A finished frame on a table](docs/images/frame.jpg)

> Three frames are built and in daily use, each in a different home (November 2026). Battery
> life is still being measured: after the sleep fix in firmware 0.6.5 the frames average roughly
> 0.8–1.2 mA, worked out from the battery voltage over several days rather than measured with a
> meter. That is about 3–4 months per charge.

| | |
|---|---|
| Panel | Seeed 7.3" Spectra 6 e-paper, 800 × 480, six inks (black, white, red, yellow, blue, green); a full redraw takes 31.5 s |
| Board | Seeed XIAO ePaper Display Board EE04 with a XIAO ESP32-S3 Plus (16 MB flash, 8 MB PSRAM) |
| Battery | 2500 mAh LiPo (103450) in the foot, charged over USB-C by the board |
| Enclosure | 173 × 123 × 4 mm sheet leaning back 12°, a 157 × 64 × 15.5 mm foot behind it; four PLA parts, about 171 g |
| Wake-ups | Every hour from 09:00 to 21:00, then 00:00, 03:00 and 06:00, set per frame on the server. A check-in with nothing new takes 3–5 s awake; one with a new picture about 39 s |
| Server | Go and SQLite on a Raspberry Pi 4. Frames reach it through a Cloudflare Tunnel, the control panel over Tailscale |
| Updates | Firmware over HTTPS from the server, with bootloader rollback if a new version does not check in |

<img src="docs/images/redraw.gif" width="420" align="right" alt="A frame redrawing from a landscape to a photo of Tower Bridge">

**What it does**

- One picture a day, changing at a time you set. "Show now" puts a picture on one frame or all of
  them until the next change.
- Drag photos onto the control panel. A crop editor shaped like the frame lets you fill the
  panel, show the whole photo on a paper, black or blurred border, or anything in between.
  Big phone photos are shrunk in the browser first, without their location data.
- Photos, short text messages and web pages, all dithered on the server to the panel's six inks.
- A new frame shows a QR code: join its setup network with a phone, pick the Wi-Fi, give it a
  name and an email, then accept it in the control panel.
- Emails to each frame's owner: welcome, low battery, offline for a day, and "charged, you can
  unplug it".

*Right: a real frame redrawing, sped up. E-paper keeps the picture without power.*

<br clear="right">

## The control panel

| | |
|---|---|
| ![Overview: three frames with their pictures, battery and signal](docs/images/panel_overview.png) | ![Crop editor: a portrait photo shown whole on a paper border](docs/images/panel_crop.png) |

The overview shows every frame as it looks on the wall, with its battery, signal and next
check-in. The crop editor works in the panel's 5:3 window; "Panel view" shows the dithered result
before saving.

<img src="docs/images/email.png" width="340" align="right" alt="Low-battery email showing the frame and its picture">

The emails use the same look: the picture the frame is showing, inside its brown bezel, with its
battery. They are sent through Resend from a send-only address, in the background so a frame never
waits on the mail server.

<br clear="right">

## The frame

| | | |
|---|---|---|
| ![The parts pulled apart](docs/images/exploded.jpg) | ![The back: a white foot with the buttons and USB-C](docs/images/back.jpg) | ![Inside the foot from above: battery, board and antenna](docs/images/inside.jpg) |

The sheet is the panel between a Cocoa Brown bezel and a white chassis. The board, battery and
antenna lie in the foot behind it, so from the front there is only the picture and its border. The
two buttons are flexures cut into the foot's rear wall. Seen from the back, the right one refreshes
on a short press and opens Wi-Fi setup when held for 10 s; the left one refreshes.

## Build one

1. **Print** the four parts in [`stl/`](stl/) (below).
2. **Buy** the [parts](#parts) and **assemble** them ([steps](#assembly)).
3. **Set up the server** on a Raspberry Pi: a Cloudflare Tunnel for the frames, Tailscale for the
   control panel, then `server/deploy/deploy.sh` from your computer. See
   [server/README.md](server/README.md).
4. **Flash the firmware** once over USB:
   ```
   cd firmware
   cp secrets.ini.example secrets.ini     # your server's address and an update password
   pio run -e frame -t upload
   ```
   Later versions go out from the control panel (More, Firmware).
5. **Set up the frame** with a phone from the QR code on its screen, and accept it in the control
   panel. It shows today's picture within a minute.

### Printing

All parts are oriented for printing: no supports, no brim. Bambu PLA Basic on a smooth PEI plate.

| File | Colour | Notes |
|---|---|---|
| `bezel.stl` | Cocoa Brown | The visible face; its surface is the bed's, so use a clean plate. 0.12 mm layers |
| `chassis.stl` | Jade White | Back of the sheet and floor of the foot. Keep the file's orientation and print slowly; ironing on top |
| `cap.stl` | Jade White | Top of the foot, with the board's pins and the two flexure buttons |
| `bottom.stl` | Jade White | 1.5 mm plate under the frame; the screws go through it |

### Parts

- Seeed 7.3" Spectra 6 panel (SKU 100064541)
- Seeed XIAO ePaper Display Board EE04 with XIAO ESP32-S3 Plus (SKU 100075670, antenna included)
- Single-cell LiPo with protection, at most 10 × 40 × 50 mm (103450, 2500 mAh), JST PH 2.0 plug
- 4 M3 heat-set inserts (4 mm long, 4.9 mm outside) and 4 M3 × 8 countersunk screws (DIN 965)
- Double-sided tape for the battery, 4 thin adhesive feet

### Assembly

1. Cap upside down: press the four inserts into its bosses with a soldering iron (220–230 °C).
2. Stick the antenna under the cap's top, right of the pins. Set the board on the pins, buttons towards the rear wall, and plug the antenna in.
3. Bezel face down on a cloth; lay the glass in, picture side down, tail at the wide border.
4. Hook the chassis' top edge under the bezel's top wall and press it onto the glass; the tail comes up through the slot.
5. Stand it up. Tape the battery into its pocket and plug it in, **red wire to +** (check before plugging). Lower the cap; the wires lie over the board.
6. Face down again, four screws from below. Through the window, push the tail into the connector and close its lock. Check that a picture shows.
7. Take the screws out, lay the bottom plate on with its plug in the window, put the screws back, stick on the feet.

## How it works

```
 you ─ photo ─► control panel (Tailscale) ─► server on the Pi
                                               crop, colour, dither to 6 inks
                                               800 × 480 at 4 bits a pixel = 192 kB
                                                      │
                                   Cloudflare Tunnel, HTTPS, a token per frame
                                                      │
 frame: deep sleep ─► timer or button ─► Wi-Fi ─► check in (battery, signal, what it shows)
          ▲                                          │
          │            new picture? download, check SHA-256, draw (31 s)
          └──────── sleep until the time the server gave ◄┘
```

The frame never decides what to show: the server answers every check-in with the picture for that
frame, the time of its next check-in and, when there is one, a firmware update. A frame on a
charger stays awake and checks in every 30 seconds instead.

**Battery.** The board has no fuel gauge, so the percentage comes from the battery voltage, read
before Wi-Fi starts. The server keeps every reading, estimates the days left, and sends the
low-battery and "charged" emails from it. One finding while measuring: putting the frame to sleep
froze every pin in its last state, so the panel's control lines stayed high into the unpowered
panel all night. Releasing them before sleep (firmware 0.6.5) cut the drain clearly on the two
frames that got it first, compared with the one that did not.

## Repository

| Path | What |
|---|---|
| `stl/` | the four printed parts |
| `firmware/src/main.cpp` | boot, the battery wake (check in, draw, sleep), the always-on mode on a charger, buttons |
| `firmware/src/power.cpp` | deep sleep, wake reasons, state kept across sleeps, charger detection from the voltage |
| `firmware/src/server_link.cpp` | check-ins, picture download, firmware updates with rollback, joining as a new frame |
| `firmware/src/wifi_setup.cpp`, `portal_page.h` | Wi-Fi, the setup network and the page the phone shows |
| `firmware/src/screens.cpp` | the picture, setup QR, "charge me" and status screens |
| `firmware/tools/` | photo converter for local tests, bitmap generator, a patch for the display library's idle wait |
| `server/*.go` | API for the frames, control panel, rendering and dithering, rotation and schedules, emails, backups |
| `server/templates/`, `server/static/` | control panel and email templates, styles, fonts |
| `server/deploy/` | build-and-install script, systemd units, the Cloudflare Tunnel config template |
| `server/tools/sim_frame.py` | a simulated frame for trying the server without hardware |

Secrets stay out of the repository: the firmware reads its server address and update password from
`firmware/secrets.ini`, the deploy script reads the Pi's address and tunnel from
`server/deploy/site.env`, and the server keeps its passwords and keys in its own settings file on
the Pi, created there on the first install. The first two have an `.example` next to them.

## Credits

Built by [Thanasis Sourlas](https://sourlas.com) using [Claude Code](https://claude.com/claude-code) as a coding assistant.

[Seeed_GFX2](https://github.com/Seeed-Studio/Seeed_GFX2) drives the panel; [ArduinoJson](https://arduinojson.org),
[golang.org/x/image](https://pkg.go.dev/golang.org/x/image) and [modernc SQLite](https://pkg.go.dev/modernc.org/sqlite)
do the rest. Fonts: Noto Sans for the frames' text and Inter / Inter Tight for the control panel, both under the
SIL Open Font License (`server/fonts/OFL.txt`, `server/static/fonts/OFL.txt`).

Released under the [MIT License](LICENSE): code, firmware and the printed parts. The fonts keep their own
license.
