package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPackMatchesFirmware(t *testing.T) {
	ix := new(Indexed)
	ix[0][0], ix[0][1] = InkBlack, InkWhite // F0
	ix[0][2], ix[0][3] = InkRed, InkYellow  // 6B
	ix[0][4], ix[0][5] = InkBlue, InkGreen  // D2
	b := ix.Pack()
	if len(b) != FrameBytes || b[0] != 0xF0 || b[1] != 0x6B || b[2] != 0xD2 {
		t.Fatalf("pack: %x", b[:3])
	}
}

func TestScheduleAcrossMidnight(t *testing.T) {
	loc := time.UTC
	s := Schedule{Days: 1 << 0, StartMin: 22 * 60, EndMin: 6 * 60} // Monday 22:00 to Tuesday 06:00
	mon := time.Date(2026, 11, 16, 23, 0, 0, 0, loc)               // a Monday
	if _, ok := scheduleMatch(s, mon); !ok {
		t.Error("Monday 23:00 should match")
	}
	if _, ok := scheduleMatch(s, mon.Add(6*time.Hour)); !ok {
		t.Error("Tuesday 05:00 should match")
	}
	if _, ok := scheduleMatch(s, mon.Add(8*time.Hour)); ok {
		t.Error("Tuesday 07:00 should not match")
	}
}

// RENDER_OUT=dir go test -run TestRenderSamples writes previews to look at.
func TestRenderSamples(t *testing.T) {
	out := os.Getenv("RENDER_OUT")
	if out == "" {
		t.Skip("set RENDER_OUT to write sample renders")
	}
	ix := RenderText(TextParams{Title: "Καλά Χριστούγεννα!", Body: "Σας αγαπάμε πολύ. Τα λέμε την Κυριακή για φαγητό στις δύο.\n\nWith love from Amsterdam",
		Size: "m", Background: "white", From: "Βασίλης", ShowDate: true, Date: "24.12.2026"}, nil)
	os.WriteFile(filepath.Join(out, "text.png"), ix.PreviewPNG(), 0o644)
	if photo := os.Getenv("RENDER_PHOTO"); photo != "" {
		data, err := os.ReadFile(photo)
		if err != nil {
			t.Fatal(err)
		}
		img, err := DecodePhoto(data)
		if err != nil {
			t.Fatal(err)
		}
		t0 := time.Now()
		ix := DitherImage(Compose(img, ImageParams{Fit: "fit"}), FloydSteinberg)
		t.Logf("fit + dither: %v", time.Since(t0))
		os.WriteFile(filepath.Join(out, "photo_fit.png"), ix.PreviewPNG(), 0o644)
		bg := Compose(img, ImageParams{Fit: "fill", FocusY: 0.4, FocusX: 0.5})
		ix = RenderText(TextParams{Title: "Happy birthday!", Body: "22 already. Love you.", Size: "l", Background: "photo", From: "Vasilis", ShowDate: true, Date: "18.11.2026"}, bg)
		os.WriteFile(filepath.Join(out, "text_photo.png"), ix.PreviewPNG(), 0o644)
	}
}
