package main

import (
	"image"
	"image/color"
	"testing"
)

func solid(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, 255
	}
	return img
}

func isWhite(c color.Color) bool {
	r, g, b, _ := c.RGBA()
	return r > 0xf000 && g > 0xf000 && b > 0xf000
}

func TestComposeInBetween(t *testing.T) {
	photo := solid(900, 1200, color.RGBA{30, 60, 200, 255}) // portrait, blue
	// fill: covers everything
	out := Compose(photo, ImageParams{Fit: "fill", Zoom: 1, FocusX: .5, FocusY: .5, Saturation: 1, Contrast: 1})
	if isWhite(out.At(5, 240)) || isWhite(out.At(795, 240)) {
		t.Error("fill must cover the canvas")
	}
	// whole on paper: white at the sides and an 18 px border top and bottom
	out = Compose(photo, ImageParams{Fit: "fit", Background: "paper", Saturation: 1, Contrast: 1})
	if !isWhite(out.At(100, 240)) || !isWhite(out.At(400, 9)) || isWhite(out.At(400, 240)) {
		t.Error("whole on paper: wrong layout")
	}
	// in between: 0.8 of fill, pushed to the left: photo at the left edge, paper on the right
	out = Compose(photo, ImageParams{Fit: "fill", Background: "paper", Zoom: 0.8, FocusX: 0.0001, FocusY: .5, Saturation: 1, Contrast: 1})
	if isWhite(out.At(3, 240)) || !isWhite(out.At(797, 240)) {
		t.Error("in between, left: the photo should touch the left edge with paper on the right")
	}
	// 0.8 of fill of a portrait is still taller than the canvas: it crops top and bottom
	if isWhite(out.At(3, 2)) || isWhite(out.At(3, 477)) {
		t.Error("in between: a portrait at 0.8 still covers the full height")
	}
	// black background stays pure black even with a brightness boost (only the photo is boosted)
	out = Compose(photo, ImageParams{Fit: "fit", Background: "black", Saturation: 1.3, Contrast: 1.2, Brightness: 0.2})
	if r, g, b, _ := out.At(20, 240).RGBA(); r|g|b != 0 {
		t.Errorf("black border changed by the boost: %v %v %v", r, g, b)
	}
}
