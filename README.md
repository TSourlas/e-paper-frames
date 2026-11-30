# E-paper photo frames

Wi-Fi photo frames on a 7.3" Spectra 6 e-paper panel, run by a small server on a Raspberry Pi.
Each frame wakes on a schedule, asks the server what to show, redraws only when the picture
changed, and sleeps in between on a 2500 mAh battery.

| Folder | What it is |
|---|---|
| `stl/` | The four printed parts, ready to slice |
| `firmware/` | What runs on the frames (ESP32-S3, PlatformIO) |
| `server/` | What runs on the Pi (Go): the frames' API, the control panel, emails |

## The frame

A 4 mm sheet that leans back 12 degrees and stands by itself. The board, battery and buttons
lie in a low foot behind it, so from the front you see only the sheet.

| | |
|---|---|
| Sheet | 173.3 x 123.4 x 4.0 mm |
| Foot | 157 wide, 64 deep, 15.5 high |
| Border around the picture | 7.2 mm top and sides, 21.3 mm bottom |
| Weight | about 171 g with the battery |
| Fasteners | 4 heat-set inserts, 4 M3x8 countersunk screws, all underneath |

### What to buy

- Seeed 7.3" Spectra 6 panel (SKU 100064541)
- Seeed XIAO ePaper Display Board EE04 with XIAO ESP32-S3 Plus (SKU 100075670, comes with the antenna)
- LiPo battery, single cell, with protection, at most 10 x 40 x 50 mm (103450, 2500 mAh), JST PH 2.0 plug, red wire to the board's +
- 4 x M3 heat-set inserts, 4 mm long, 4.9 mm outer diameter
- 4 x M3x8 countersunk screws (DIN965)
- Double-sided tape for the battery, 4 thin adhesive feet

### Printing (`stl/`)

All parts are oriented for printing. No supports, no brim. Bambu PLA Basic, smooth PEI plate.

| File | Colour | Notes |
|---|---|---|
| `bezel.stl` | Cocoa Brown | The visible face: its surface is the bed's, so use a clean plate. 0.12 mm layers |
| `chassis.stl` | Jade White | The back of the sheet and the floor of the foot. Keep the file's orientation and print slowly. 0.12 mm, ironing on top |
| `cap.stl` | Jade White | Top of the foot, with the board's pins and the two flexure buttons |
| `bottom.stl` | Jade White | 1.5 mm plate under the frame; the screws go through it |

### Assembly

1. Cap upside down: press the four inserts into its bosses with a soldering iron (220-230 °C).
2. Stick the antenna under the cap's top, right of the pins. Set the board on the pins, buttons towards the rear wall, and plug the antenna in.
3. Bezel face down on a cloth; lay the glass in, picture side down, tail at the wide border.
4. Hook the chassis' top edge under the bezel's top wall and press it onto the glass; the tail comes up through the slot.
5. Stand it up. Tape the battery into its pocket and plug it in (red to +). Lower the cap; the wires lie over the board.
6. Face down again, four screws from below. Through the window, push the tail into the connector and close its lock. Check that a picture shows.
7. Take the screws out, lay the bottom plate on with its plug in the window, put the screws back, stick on the feet.

Seen from the back: the right button refreshes on a short press and opens Wi-Fi setup when held for 10 s; the left button refreshes.

## Firmware (`firmware/`)

PlatformIO (pioarduino, Arduino-ESP32 3.3) with Seeed_GFX2.

```
cp secrets.ini.example secrets.ini      # OTA password
pio run -e frame -t upload              # first flash, over USB
pio run -e ota -t upload                # later, over the local network
```

After the first flash, updates go out from the server's control panel (More, Firmware) over HTTPS,
with rollback if a new version does not reach the server. A new frame shows a QR code: join its
setup network with a phone, pick the Wi-Fi and enter a name and an email, then accept the frame
in the control panel. `tools/convert.py` turns a photo into the panel's format for local tests.

## Server (`server/`)

Go and SQLite on a Raspberry Pi, reached by the frames through a Cloudflare Tunnel and by the
control panel over Tailscale. Setup, deploy, backups and logs: `server/README.md`.

The enclosure's design source (CadQuery model, renders, print projects, test prints) is not in
this tree any more; it is in the history, up to commit e5cc928.
