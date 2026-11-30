package main

// Spectra 6 palette, dithering and the frame buffer format the firmware draws.

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
)

const (
	W          = 800
	H          = 480
	FrameBytes = W * H / 2 // 4 bpp, two pixels per byte
)

// Ink is one of the panel's six colours.
//
//	Code: the 4-bit value the firmware's frame buffer uses (Seeed_GFX2 colourful mode).
//	Look: how the ink looks on the real panel, in sRGB. Dithering aims at these, not at pure
//	      RGB, so mixes come out believable. Calibrate by photographing the colour-bar test in
//	      daylight next to white paper and sampling each bar (white balance on the paper).
type Ink struct {
	Name string
	Code byte
	Look [3]float64
}

var Inks = []Ink{
	{"black", 0x0F, [3]float64{28, 26, 32}},
	{"white", 0x00, [3]float64{222, 222, 214}},
	{"yellow", 0x0B, [3]float64{212, 192, 24}},
	{"red", 0x06, [3]float64{160, 38, 32}},
	{"blue", 0x0D, [3]float64{38, 70, 150}},
	{"green", 0x02, [3]float64{52, 96, 66}},
}

const (
	InkBlack = iota
	InkWhite
	InkYellow
	InkRed
	InkBlue
	InkGreen
)

func inkIndex(name string) int {
	for i, k := range Inks {
		if k.Name == name {
			return i
		}
	}
	return InkWhite
}

// Indexed is an 800x480 picture of ink indices (0..5).
type Indexed [H][W]uint8

type Dither string

const (
	FloydSteinberg Dither = "floyd-steinberg"
	Atkinson       Dither = "atkinson"
)

// DitherImage maps an RGB picture (exactly W x H) to the inks. The picture's tonal range is
// squeezed into the inks' range first (black ink to white ink), so highlights and shadows
// dither smoothly instead of clipping.
func DitherImage(src image.Image, algo Dither) *Indexed {
	lo, hi := Inks[InkBlack].Look, Inks[InkWhite].Look
	buf := make([][3]float64, W*H)
	b := src.Bounds()
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			r, g, bb, _ := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
			c := [3]float64{float64(r) / 65535, float64(g) / 65535, float64(bb) / 65535}
			for k := 0; k < 3; k++ {
				buf[y*W+x][k] = lo[k] + c[k]*(hi[k]-lo[k])
			}
		}
	}
	out := new(Indexed)
	type tap struct {
		dx, dy int
		w      float64
	}
	var taps []tap
	if algo == Atkinson {
		// spreads only 6/8 of the error: lighter, crisper, loses some shadow detail
		taps = []tap{{1, 0, 1.0 / 8}, {2, 0, 1.0 / 8}, {-1, 1, 1.0 / 8}, {0, 1, 1.0 / 8}, {1, 1, 1.0 / 8}, {0, 2, 1.0 / 8}}
	} else {
		taps = []tap{{1, 0, 7.0 / 16}, {-1, 1, 3.0 / 16}, {0, 1, 5.0 / 16}, {1, 1, 1.0 / 16}}
	}
	for y := 0; y < H; y++ {
		// serpentine scan: alternate direction each row, avoids diagonal worms
		ltr := y%2 == 0
		for i := 0; i < W; i++ {
			x := i
			if !ltr {
				x = W - 1 - i
			}
			p := buf[y*W+x]
			// keep accumulated error bounded: unbounded values at hard edges make the
			// colour distance meaningless and the error runs away into stripes
			for k := 0; k < 3; k++ {
				p[k] = clamp(p[k], -48, 303)
			}
			best, bestD := 0, 1e18
			for k, ink := range Inks {
				d := sqDist(p, ink.Look)
				if d < bestD {
					best, bestD = k, d
				}
			}
			out[y][x] = uint8(best)
			e := [3]float64{p[0] - Inks[best].Look[0], p[1] - Inks[best].Look[1], p[2] - Inks[best].Look[2]}
			for _, t := range taps {
				dx := t.dx
				if !ltr {
					dx = -dx
				}
				nx, ny := x+dx, y+t.dy
				if nx < 0 || nx >= W || ny >= H {
					continue
				}
				q := &buf[ny*W+nx]
				for k := 0; k < 3; k++ {
					q[k] += e[k] * t.w
				}
			}
		}
	}
	return out
}

// sqDist weights the channels roughly like the eye (the "redmean" approximation).
func sqDist(a, b [3]float64) float64 {
	rm := clamp((a[0]+b[0])/2, 0, 255)
	dr, dg, db := a[0]-b[0], a[1]-b[1], a[2]-b[2]
	return (2+rm/256)*dr*dr + 4*dg*dg + (2+(255-rm)/256)*db*db
}

// Pack turns ink indices into the firmware's frame buffer: 4 bpp, left pixel in the high
// nibble, rows top to bottom.
func (ix *Indexed) Pack() []byte {
	out := make([]byte, FrameBytes)
	for y := 0; y < H; y++ {
		for x := 0; x < W; x += 2 {
			out[y*W/2+x/2] = Inks[ix[y][x]].Code<<4 | Inks[ix[y][x+1]].Code
		}
	}
	return out
}

// PreviewPNG draws the indices with the inks' real look: what the panel will show.
func (ix *Indexed) PreviewPNG() []byte {
	pal := make(color.Palette, len(Inks))
	for i, k := range Inks {
		pal[i] = color.RGBA{uint8(k.Look[0]), uint8(k.Look[1]), uint8(k.Look[2]), 255}
	}
	img := image.NewPaletted(image.Rect(0, 0, W, H), pal)
	for y := 0; y < H; y++ {
		copy(img.Pix[y*img.Stride:y*img.Stride+W], ix[y][:])
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}
