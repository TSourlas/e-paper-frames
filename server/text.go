package main

import (
	_ "embed"
	"image"
	"image/color"
	"image/draw"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

//go:embed fonts/NotoSans-Regular.ttf
var fontRegularTTF []byte

//go:embed fonts/NotoSans-Bold.ttf
var fontBoldTTF []byte

type TextParams struct {
	Title      string `json:"title"`
	Body       string `json:"body"`
	Size       string `json:"size"`       // "s", "m", "l"
	Background string `json:"background"` // an ink name, or "photo"
	PhotoID    int64  `json:"photo_id"`   // image item used when Background is "photo"
	TextInk    string `json:"text_ink"`   // optional; picked for contrast when empty
	From       string `json:"from"`       // signature, e.g. "Vasilis"
	ShowDate   bool   `json:"show_date"`
	Date       string `json:"date"`  // fixed when the message is saved, so the render is stable
	Align      string `json:"align"` // "center" (default) or "left"
}

var (
	fontsOnce        sync.Once
	fontReg, fontBld *opentype.Font
	faceCache        = map[string]font.Face{}
	faceMu           sync.Mutex
)

func loadFonts() {
	var err error
	if fontReg, err = opentype.Parse(fontRegularTTF); err != nil {
		panic(err)
	}
	if fontBld, err = opentype.Parse(fontBoldTTF); err != nil {
		panic(err)
	}
}

func face(bold bool, px float64) font.Face {
	fontsOnce.Do(loadFonts)
	key := strconv.FormatBool(bold) + strconv.FormatFloat(px, 'f', 1, 64)
	faceMu.Lock()
	defer faceMu.Unlock()
	if f, ok := faceCache[key]; ok {
		return f
	}
	f := fontReg
	if bold {
		f = fontBld
	}
	fc, err := opentype.NewFace(f, &opentype.FaceOptions{Size: px, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		panic(err)
	}
	faceCache[key] = fc
	return fc
}

// wrap breaks text into lines no wider than maxW. Blank lines in the input are kept.
func wrap(f font.Face, text string, maxW int) []string {
	var lines []string
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			lines = append(lines, "")
			continue
		}
		cur := ""
		for _, w := range words {
			// a single word wider than the line is broken by characters
			for font.MeasureString(f, w).Ceil() > maxW {
				cut := len([]rune(w))
				for cut > 1 && font.MeasureString(f, string([]rune(w)[:cut])).Ceil() > maxW {
					cut--
				}
				if cur != "" {
					lines = append(lines, cur)
					cur = ""
				}
				lines = append(lines, string([]rune(w)[:cut]))
				w = string([]rune(w)[cut:])
			}
			try := w
			if cur != "" {
				try = cur + " " + w
			}
			if font.MeasureString(f, try).Ceil() <= maxW {
				cur = try
			} else {
				lines = append(lines, cur)
				cur = w
			}
		}
		lines = append(lines, cur)
	}
	return lines
}

type textBlock struct {
	lines []string
	face  font.Face
	lineH int
}

func (b textBlock) height() int { return len(b.lines) * b.lineH }

// RenderText draws a message. bg is an optional photo (already composed to 800x480) for
// Background "photo".
func RenderText(p TextParams, bg *image.RGBA) *Indexed {
	sizes := map[string][2]float64{"s": {42, 28}, "m": {58, 36}, "l": {76, 46}}
	sz, ok := sizes[p.Size]
	if !ok {
		sz = sizes["m"]
	}
	margin := 56
	maxW := W - 2*margin
	sig := strings.TrimSpace(p.From)
	if sig != "" {
		sig = "— " + sig
	}
	if p.ShowDate && p.Date != "" {
		if sig != "" {
			sig += " · "
		}
		sig += p.Date
	}
	sigH := 0
	if sig != "" {
		sigH = 50
	}
	panel := p.Background == "photo" && bg != nil
	availH := H - 2*margin - sigH
	if panel {
		availH -= 40 // padding inside the panel
	}

	// shrink until title + body fit
	var title, body textBlock
	scale := 1.0
	for ; scale > 0.35; scale -= 0.05 {
		tf, bf := face(true, sz[0]*scale), face(false, sz[1]*scale)
		title = textBlock{face: tf, lineH: int(sz[0] * scale * 1.22)}
		body = textBlock{face: bf, lineH: int(sz[1] * scale * 1.35)}
		if strings.TrimSpace(p.Title) != "" {
			title.lines = wrap(tf, strings.TrimSpace(p.Title), maxW)
		}
		if strings.TrimSpace(p.Body) != "" {
			body.lines = wrap(bf, strings.TrimSpace(p.Body), maxW)
		}
		gap := 0
		if len(title.lines) > 0 && len(body.lines) > 0 {
			gap = int(sz[1] * scale * 0.8)
		}
		if title.height()+gap+body.height() <= availH {
			break
		}
	}
	gap := 0
	if len(title.lines) > 0 && len(body.lines) > 0 {
		gap = body.lineH / 2
	}
	blockH := title.height() + gap + body.height()
	top := margin + (availH-blockH)/2
	if panel {
		top += 20
	}

	// background
	var ix *Indexed
	bgInk := inkIndex(p.Background)
	if panel {
		canvas := image.NewRGBA(image.Rect(0, 0, W, H))
		draw.Draw(canvas, canvas.Bounds(), bg, image.Point{}, draw.Src)
		// a light panel behind the words, so they read on any photo
		widest := 0
		for _, bl := range []textBlock{title, body} {
			for _, l := range bl.lines {
				if w := font.MeasureString(bl.face, l).Ceil(); w > widest {
					widest = w
				}
			}
		}
		pw := widest + 64
		if pw > W-48 {
			pw = W - 48
		}
		px0 := (W - pw) / 2
		if p.Align == "left" {
			px0 = margin - 32
		}
		r := image.Rect(px0, top-28, px0+pw, top+blockH+20)
		lighten(canvas, r, 0.86)
		ix = DitherImage(canvas, FloydSteinberg)
		// solid white inside the panel keeps the letters' edges clean
		fillRect(ix, r.Inset(6), InkWhite)
		bgInk = InkWhite
	} else {
		ix = new(Indexed)
		fillRect(ix, image.Rect(0, 0, W, H), bgInk)
	}

	textInk := contrastInk(bgInk)
	if p.TextInk != "" {
		textInk = inkIndex(p.TextInk)
	}
	y := top
	for _, bl := range []textBlock{title, body} {
		for _, l := range bl.lines {
			drawLine(ix, bl.face, l, y, margin, maxW, p.Align, textInk)
			y += bl.lineH
		}
		if bl.face == title.face && len(title.lines) > 0 {
			y += gap
		}
	}
	if sig != "" {
		sf := face(false, 26)
		sigInk := textInk
		if panel {
			sigInk = InkWhite
			// on photos the signature sits on a small white tag of its own
			w := font.MeasureString(sf, sig).Ceil()
			fillRect(ix, image.Rect(W-margin-w-16, H-margin-26, W-margin+12, H-margin+16), InkWhite)
			sigInk = InkBlack
		}
		w := font.MeasureString(sf, sig).Ceil()
		drawText(ix, sf, sig, W-margin-w, H-margin-22, sigInk)
	}
	return ix
}

func contrastInk(bg int) int {
	switch bg {
	case InkWhite, InkYellow:
		return InkBlack
	default:
		return InkWhite
	}
}

func lighten(img *image.RGBA, r image.Rectangle, amount float64) {
	r = r.Intersect(img.Bounds())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			i := img.PixOffset(x, y)
			for k := 0; k < 3; k++ {
				v := float64(img.Pix[i+k])
				img.Pix[i+k] = uint8(v + (255-v)*amount)
			}
		}
	}
}

func fillRect(ix *Indexed, r image.Rectangle, ink int) {
	r = r.Intersect(image.Rect(0, 0, W, H))
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			ix[y][x] = uint8(ink)
		}
	}
}

func drawLine(ix *Indexed, f font.Face, s string, top, margin, maxW int, align string, ink int) {
	x := margin
	if align != "left" {
		x = margin + (maxW-font.MeasureString(f, s).Ceil())/2
	}
	drawText(ix, f, s, x, top, ink)
}

// drawText renders with anti-aliasing into a mask, then sets every pixel at least half
// covered to the ink: hard edges, no dithered fringes.
func drawText(ix *Indexed, f font.Face, s string, x, top int, ink int) {
	m := f.Metrics()
	mask := image.NewAlpha(image.Rect(0, 0, W, H))
	d := &font.Drawer{Dst: mask, Src: image.NewUniform(color.Alpha{255}), Face: f,
		Dot: fixed.Point26_6{X: fixed.I(x), Y: fixed.I(top) + m.Ascent}}
	d.DrawString(s)
	for y := 0; y < H; y++ {
		row := mask.Pix[y*mask.Stride : y*mask.Stride+W]
		for xx, a := range row {
			if a >= 128 {
				ix[y][xx] = uint8(ink)
			}
		}
	}
}

// todayLabel is the date shown on messages, e.g. "18.11.2026".
func todayLabel(t time.Time) string { return t.Format("02.01.2006") }
