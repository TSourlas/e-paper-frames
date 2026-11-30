package main

import (
	"os"
	"path/filepath"
	"testing"
)

// WHOLE_PHOTO=x.jpg WHOLE_OUT=dir go test -run TestWholeSamples : the three backgrounds, as the panel shows them.
func TestWholeSamples(t *testing.T) {
	photo, out := os.Getenv("WHOLE_PHOTO"), os.Getenv("WHOLE_OUT")
	if photo == "" {
		t.Skip("set WHOLE_PHOTO and WHOLE_OUT")
	}
	data, _ := os.ReadFile(photo)
	img, err := DecodePhoto(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, bg := range []string{"paper", "black", "blur"} {
		p := ImageParams{Fit: "fit", Background: bg}
		p.defaults()
		ix := DitherImage(Compose(img, p), p.Dither)
		os.WriteFile(filepath.Join(out, "whole_"+bg+".png"), ix.PreviewPNG(), 0o644)
	}
	p := ImageParams{Fit: "fill", Background: "black", Zoom: 0.7, FocusX: 0.0001, FocusY: 0.0001}
	p.defaults()
	os.WriteFile(filepath.Join(out, "between_panel.png"), DitherImage(Compose(img, p), p.Dither).PreviewPNG(), 0o644)
}
