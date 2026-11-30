package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

type ImageParams struct {
	Fit        string  `json:"fit"`        // "fill" (crop to fill) or "fit" (the whole photo)
	Background string  `json:"background"` // fit: "paper" (white with a margin), "black" or "blur"
	FocusX     float64 `json:"focus_x"`    // crop centre for "fill", 0..1
	FocusY     float64 `json:"focus_y"`
	Saturation float64 `json:"saturation"` // 1 = unchanged
	Contrast   float64 `json:"contrast"`
	Brightness float64 `json:"brightness"` // added, -0.3..0.3
	Zoom       float64 `json:"zoom"`       // fill: 1 = just fills the panel, up to 5 = cut in closer
	Dither     Dither  `json:"dither"`
}

func (p *ImageParams) defaults() {
	if p.Fit != "fit" {
		p.Fit = "fill"
	}
	if p.FocusX == 0 && p.FocusY == 0 {
		p.FocusX, p.FocusY = 0.5, 0.5
	}
	if p.Saturation == 0 {
		p.Saturation = 1.35
	}
	if p.Contrast == 0 {
		p.Contrast = 1.1
	}
	if p.Dither != Atkinson {
		p.Dither = FloydSteinberg
	}
	if p.Zoom == 0 {
		p.Zoom = 1 // unset: fill
	}
	p.Zoom = clamp(p.Zoom, 0.05, 5) // below 1: smaller than the frame, the background shows
	if p.Background != "black" && p.Background != "blur" {
		p.Background = "paper"
	}
}

// paperMargin: the white border around a whole photo on paper, in panel pixels.
const paperMargin = 18

// DecodePhoto reads JPEG/PNG/WebP/GIF and applies the JPEG EXIF orientation, so phone photos
// come out the right way up.
func DecodePhoto(data []byte) (image.Image, error) {
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if format == "jpeg" {
		img = orient(img, jpegOrientation(data))
	}
	return img, nil
}

// jpegOrientation finds the EXIF Orientation tag (1..8); 1 when absent.
func jpegOrientation(b []byte) int {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return 1
	}
	i := 2
	for i+4 <= len(b) {
		if b[i] != 0xFF {
			return 1
		}
		marker := b[i+1]
		size := int(binary.BigEndian.Uint16(b[i+2:]))
		if marker == 0xDA || size < 2 || i+2+size > len(b) {
			return 1
		}
		seg := b[i+4 : i+2+size]
		if marker == 0xE1 && len(seg) > 14 && string(seg[:6]) == "Exif\x00\x00" {
			t := seg[6:]
			var bo binary.ByteOrder = binary.BigEndian
			if string(t[:2]) == "II" {
				bo = binary.LittleEndian
			}
			off := int(bo.Uint32(t[4:]))
			if off+2 > len(t) {
				return 1
			}
			n := int(bo.Uint16(t[off:]))
			for e := 0; e < n; e++ {
				p := off + 2 + e*12
				if p+12 > len(t) {
					return 1
				}
				if bo.Uint16(t[p:]) == 0x0112 {
					v := int(bo.Uint16(t[p+8:]))
					if v >= 1 && v <= 8 {
						return v
					}
					return 1
				}
			}
			return 1
		}
		i += 2 + size
	}
	return 1
}

func orient(src image.Image, o int) image.Image {
	if o <= 1 || o > 8 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	ow, oh := w, h
	if o >= 5 {
		ow, oh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, ow, oh))
	rgba, fast := src.(*image.RGBA) // copy bytes directly; At/Set would allocate per pixel
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch o {
			case 2:
				dx, dy = w-1-x, y
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = x, h-1-y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			if fast {
				si, di := rgba.PixOffset(b.Min.X+x, b.Min.Y+y), dst.PixOffset(dx, dy)
				copy(dst.Pix[di:di+4], rgba.Pix[si:si+4])
			} else {
				dst.Set(dx, dy, src.At(b.Min.X+x, b.Min.Y+y))
			}
		}
	}
	return dst
}

// Compose fits a photo onto the 800x480 canvas.
// Compose places a photo on the 800x480 canvas. One rule covers every case:
//   - zoom 1 is the scale at which the photo just covers the canvas ("fill"); the smallest zoom
//     shows the whole photo (on paper with an 18 px border, else edge to edge), up to 5x closer
//   - focus (0..1) places the photo: offset = (canvas - photo) * focus, which crops when the
//     photo is bigger than the canvas and slides it within the canvas when it is smaller
//   - where the photo does not cover, the background shows: paper, black, or a blurred copy
//
// The crop editor in the admin computes the same thing in the browser.
func Compose(src image.Image, p ImageParams) *image.RGBA {
	p.defaults()
	b := src.Bounds()
	sw, sh := float64(b.Dx()), float64(b.Dy())
	dst := image.NewRGBA(image.Rect(0, 0, W, H))
	z, zmin := p.Zoom, wholeZoom(sw, sh, p.Background)
	if p.Fit == "fit" {
		z = zmin
	}
	z = clamp(z, zmin, 5)
	scale := math.Max(W/sw, H/sh) * z
	iw, ih := sw*scale, sh*scale
	if iw < W-0.5 || ih < H-0.5 {
		switch p.Background { // pure inks for paper and black: the border dithers to nothing
		case "blur":
			fillInto(dst, src, 0.5, 0.5, 1)
			blurred := blur(dst, 18)
			fade(blurred, 0.25)
			dst = blurred
		case "black":
			draw.Draw(dst, dst.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
		default:
			draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
		}
	}
	ox, oy := (W-iw)*p.FocusX, (H-ih)*p.FocusY
	r := image.Rect(int(math.Round(ox)), int(math.Round(oy)), int(math.Round(ox+iw)), int(math.Round(oy+ih)))
	draw.CatmullRom.Scale(dst, r, src, b, draw.Src, nil)                            // opaque photo: Src, never Over (YCbCr)
	enhance(dst, r.Intersect(dst.Bounds()), p.Saturation, p.Contrast, p.Brightness) // the photo only
	return dst
}

// wholeZoom: the zoom (relative to "fill") at which the whole photo fits, inside the paper
// border when the background is paper.
func wholeZoom(sw, sh float64, background string) float64 {
	m := 0.0
	if background == "paper" || background == "" {
		m = paperMargin
	}
	return math.Min((W-2*m)/sw, (H-2*m)/sh) / math.Max(W/sw, H/sh)
}

// fillInto: the photo covers the canvas, enlarged by zoom; fx, fy (0..1) place the crop window
// (0 = left/top edge, 1 = right/bottom edge). The crop editor in the admin uses the same maths.
func fillInto(dst *image.RGBA, src image.Image, fx, fy, zoom float64) {
	b := src.Bounds()
	sw, sh := float64(b.Dx()), float64(b.Dy())
	scale := math.Max(W/sw, H/sh) * math.Max(1, zoom)
	cw, ch := W/scale, H/scale // source window that maps onto the canvas
	x0 := clamp((sw-cw)*fx, 0, sw-cw)
	y0 := clamp((sh-ch)*fy, 0, sh-ch)
	r := image.Rect(b.Min.X+int(x0), b.Min.Y+int(y0), b.Min.X+int(x0+cw+0.5), b.Min.Y+int(y0+ch+0.5)).Intersect(b)
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, r, draw.Src, nil)
}

// blur by shrinking hard and scaling back up in two smooth steps (a one-step bilinear
// upscale from a tiny image looks blocky).
func blur(src *image.RGBA, factor int) *image.RGBA {
	small := image.NewRGBA(image.Rect(0, 0, W/factor, H/factor))
	draw.CatmullRom.Scale(small, small.Bounds(), src, src.Bounds(), draw.Src, nil)
	mid := image.NewRGBA(image.Rect(0, 0, W/4, H/4))
	draw.CatmullRom.Scale(mid, mid.Bounds(), small, small.Bounds(), draw.Src, nil)
	out := image.NewRGBA(src.Bounds())
	draw.CatmullRom.Scale(out, out.Bounds(), mid, mid.Bounds(), draw.Src, nil)
	return out
}

func fade(img *image.RGBA, amount float64) {
	for i := 0; i < len(img.Pix); i += 4 {
		for k := 0; k < 3; k++ {
			v := float64(img.Pix[i+k])
			img.Pix[i+k] = uint8(v + (255-v)*amount)
		}
	}
}

func enhance(img *image.RGBA, r image.Rectangle, sat, con, bri float64) {
	r = r.Intersect(img.Bounds())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for i := img.PixOffset(r.Min.X, y); i < img.PixOffset(r.Max.X, y); i += 4 {
			r, g, b := float64(img.Pix[i])/255, float64(img.Pix[i+1])/255, float64(img.Pix[i+2])/255
			l := 0.299*r + 0.587*g + 0.114*b
			r, g, b = l+(r-l)*sat, l+(g-l)*sat, l+(b-l)*sat
			r, g, b = (r-0.5)*con+0.5+bri, (g-0.5)*con+0.5+bri, (b-0.5)*con+0.5+bri
			img.Pix[i] = uint8(clamp(r, 0, 1)*255 + 0.5)
			img.Pix[i+1] = uint8(clamp(g, 0, 1)*255 + 0.5)
			img.Pix[i+2] = uint8(clamp(b, 0, 1)*255 + 0.5)
		}
	}
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// MakeThumb is a small JPEG of the original, for the admin library.
func MakeThumb(src image.Image) []byte {
	b := src.Bounds()
	tw := 320
	th := int(float64(b.Dy()) * float64(tw) / float64(b.Dx()))
	if th < 1 {
		th = 1
	}
	t := image.NewRGBA(image.Rect(0, 0, tw, th))
	draw.ApproxBiLinear.Scale(t, t.Bounds(), src, b, draw.Src, nil)
	var out bytes.Buffer
	_ = jpeg.Encode(&out, t, &jpeg.Options{Quality: 80})
	return out.Bytes()
}

var errTooLarge = errors.New("too large: photos up to 64 megapixels can be added")

// CheckSize rejects images whose pixel count would blow the memory limit (decoded RGBA is
// 4 bytes per pixel; 24 MP is 96 MB). Bigger JPEGs (48 MP phone photos) are first made smaller
// by ShrinkJPEG.
func CheckSize(data []byte) error {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return err
	}
	if cfg.Width*cfg.Height > 24_000_000 {
		return errTooLarge
	}
	return nil
}

// boxYCbCr shrinks src into dst by averaging each block of source pixels (an area filter, the
// right one for shrinking), reading the Y, Cb and Cr planes directly. x/image/draw would go
// through At() for a YCbCr source, allocating for every sample: about 900 MB for a 48 MP photo.
func boxYCbCr(dst *image.RGBA, src *image.YCbCr) {
	sb, db := src.Bounds(), dst.Bounds()
	sw, sh, dw, dh := sb.Dx(), sb.Dy(), db.Dx(), db.Dy()
	for dy := 0; dy < dh; dy++ {
		y0, y1 := sb.Min.Y+dy*sh/dh, sb.Min.Y+(dy+1)*sh/dh
		for dx := 0; dx < dw; dx++ {
			x0, x1 := sb.Min.X+dx*sw/dw, sb.Min.X+(dx+1)*sw/dw
			var ys, cbs, crs, n int
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					ys += int(src.Y[src.YOffset(x, y)])
					c := src.COffset(x, y)
					cbs += int(src.Cb[c])
					crs += int(src.Cr[c])
					n++
				}
			}
			if n == 0 {
				continue
			}
			r, g, b := color.YCbCrToRGB(uint8(ys/n), uint8(cbs/n), uint8(crs/n))
			i := dst.PixOffset(db.Min.X+dx, db.Min.Y+dy)
			dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = r, g, b, 255
		}
	}
}

// ShrinkJPEG: a JPEG of over 24 MP (up to 64) comes back at most 4096 px on its long side,
// upright, as a new JPEG; anything else comes back unchanged. Go decodes a JPEG as YCbCr
// (1.5 bytes a pixel, 72 MB at 48 MP), and the big image is dropped as soon as the small one
// exists. The frames only ever show 800x480, so nothing visible is lost.
func ShrinkJPEG(data []byte) ([]byte, bool, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != "jpeg" || cfg.Width*cfg.Height <= 24_000_000 {
		return data, false, err
	}
	if cfg.Width*cfg.Height > 64_000_000 {
		return nil, false, errTooLarge
	}
	big, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, false, err
	}
	k := 4096 / float64(max(cfg.Width, cfg.Height))
	small := image.NewRGBA(image.Rect(0, 0, int(float64(cfg.Width)*k+0.5), int(float64(cfg.Height)*k+0.5)))
	if yc, ok := big.(*image.YCbCr); ok {
		boxYCbCr(small, yc) // reads the planes directly: no garbage per pixel
	} else {
		draw.BiLinear.Scale(small, small.Bounds(), big, big.Bounds(), draw.Src, nil)
	}
	big = nil
	var out bytes.Buffer
	err = jpeg.Encode(&out, orient(small, jpegOrientation(data)), &jpeg.Options{Quality: 90})
	return out.Bytes(), true, err
}

var _ color.Color = color.RGBA{}
