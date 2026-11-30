"""Convert photos into frames for the 7.3" Spectra 6 panel.

Each photo is cropped to fill 800x480, given a little more colour, and dithered
(Floyd-Steinberg) to the panel's six inks. The output is the panel's own frame
buffer: 4 bits per pixel, two pixels per byte, left pixel in the high nibble,
rows top to bottom, 192000 bytes. The firmware copies it straight into the buffer.

    .venv/bin/python firmware/tools/convert.py photo.jpg [more.jpg ...]
    .venv/bin/python firmware/tools/convert.py --out firmware/data/pictures --focus 0.4 photo.jpg

Writes <name>.bin into firmware/data/pictures (uploaded with `pio run -t uploadfs`)
and a <name>.png preview of the dither into firmware/previews.
"""
import argparse
import subprocess
import tempfile
from pathlib import Path

import numpy as np
from PIL import Image, ImageEnhance, ImageOps

W, H = 800, 480

# The six inks: frame-buffer code (Seeed_GFX2 colourful mode) and how the ink
# looks on the panel. The look is an estimate of the real pigments (duller
# than pure RGB), which makes the dither choose believable mixes. Tune these
# by photographing the colour-bar test next to a white sheet of paper.
INKS = [
    ("black",  0x0F, (28, 26, 32)),
    ("white",  0x00, (222, 222, 214)),
    ("yellow", 0x0B, (212, 192, 24)),
    ("red",    0x06, (160, 38, 32)),
    ("blue",   0x0D, (38, 70, 150)),
    ("green",  0x02, (52, 96, 66)),
]


def load(path: Path) -> Image.Image:
    if path.suffix.lower() in (".heic", ".heif"):
        # Pillow cannot read HEIC; macOS sips can
        tmp = Path(tempfile.mkdtemp()) / (path.stem + ".png")
        subprocess.run(["sips", "-s", "format", "png", str(path), "--out", str(tmp)],
                       check=True, capture_output=True)
        path = tmp
    return ImageOps.exif_transpose(Image.open(path)).convert("RGB")


def fit(img: Image.Image, focus: float, contain: bool) -> Image.Image:
    if contain:
        img = ImageOps.contain(img, (W, H), Image.LANCZOS)
        canvas = Image.new("RGB", (W, H), INKS[1][2])
        canvas.paste(img, ((W - img.width) // 2, (H - img.height) // 2))
        return canvas
    # fill the panel and crop the overflow; focus picks the vertical position
    # of the crop for tall photos (0 top, 0.5 centre, 1 bottom)
    return ImageOps.fit(img, (W, H), Image.LANCZOS, centering=(0.5, focus))


def dither(img: Image.Image, saturation: float, contrast: float) -> np.ndarray:
    img = ImageEnhance.Color(img).enhance(saturation)
    img = ImageEnhance.Contrast(img).enhance(contrast)
    # squeeze the photo's range into what the inks can show, so whites and
    # shadows dither smoothly instead of clipping
    lo = np.array(INKS[0][2], float)
    hi = np.array(INKS[1][2], float)
    a = np.asarray(img, float) / 255.0
    a = lo + a * (hi - lo)
    img = Image.fromarray(np.clip(a, 0, 255).astype(np.uint8))

    pal = Image.new("P", (1, 1))
    flat = [c for _, _, rgb in INKS for c in rgb]
    pal.putpalette(flat + flat[:3] * (256 - len(INKS)))
    q = img.quantize(palette=pal, dither=Image.Dither.FLOYDSTEINBERG)
    return np.asarray(q, np.uint8)  # index into INKS per pixel


def pack(idx: np.ndarray) -> bytes:
    codes = np.array([code for _, code, _ in INKS], np.uint8)[idx]
    return ((codes[:, 0::2] << 4) | codes[:, 1::2]).astype(np.uint8).tobytes()


def preview(idx: np.ndarray) -> Image.Image:
    rgb = np.array([rgb for _, _, rgb in INKS], np.uint8)[idx]
    return Image.fromarray(rgb)


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("photos", nargs="+", type=Path)
    ap.add_argument("--out", type=Path, default=Path(__file__).resolve().parents[1] / "data" / "pictures")
    ap.add_argument("--previews", type=Path, default=Path(__file__).resolve().parents[1] / "previews")
    ap.add_argument("--focus", type=float, default=0.5, help="vertical crop position, 0 top .. 1 bottom")
    ap.add_argument("--contain", action="store_true", help="fit the whole photo with white bars instead of cropping")
    ap.add_argument("--saturation", type=float, default=1.35)
    ap.add_argument("--contrast", type=float, default=1.1)
    args = ap.parse_args()

    args.out.mkdir(parents=True, exist_ok=True)
    args.previews.mkdir(parents=True, exist_ok=True)
    for p in args.photos:
        idx = dither(fit(load(p), args.focus, args.contain), args.saturation, args.contrast)
        data = pack(idx)
        assert len(data) == W * H // 2
        (args.out / f"{p.stem}.bin").write_bytes(data)
        preview(idx).save(args.previews / f"{p.stem}.png")
        counts = np.bincount(idx.ravel(), minlength=len(INKS)) / idx.size
        mix = ", ".join(f"{n} {c:.0%}" for (n, _, _), c in zip(INKS, counts))
        print(f"{p.name} -> {args.out / (p.stem + '.bin')}  ({mix})")


if __name__ == "__main__":
    main()
