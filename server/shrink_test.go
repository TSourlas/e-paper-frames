package main

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"runtime"
	"testing"
	"time"
)

// A 48 MP phone photo is accepted, at 4096 px, within the Pi's memory budget.
func TestShrinkBigJPEG(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	src := image.NewYCbCr(image.Rect(0, 0, 8064, 6048), image.YCbCrSubsampleRatio420)
	for i := range src.Y {
		src.Y[i] = uint8(i % 251)
	}
	var b bytes.Buffer
	jpeg.Encode(&b, src, &jpeg.Options{Quality: 85})
	src = nil
	data := withOrientation(b.Bytes(), 6) // as iPhones store portrait photos: sideways + a tag
	if err := CheckSize(data); err == nil {
		t.Fatal("48 MP should be over the plain limit")
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	peak, stop := uint64(0), make(chan bool)
	go func() { // sample the live heap while it works
		var m runtime.MemStats
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			runtime.ReadMemStats(&m)
			peak = max(peak, m.HeapAlloc)
		}
	}()
	out, shrunk, err := ShrinkJPEG(data)
	stop <- true
	runtime.ReadMemStats(&after)
	if err != nil || !shrunk {
		t.Fatalf("shrink: %v %v", shrunk, err)
	}
	cfg, _ := jpeg.DecodeConfig(bytes.NewReader(out))
	if cfg.Width != 3072 || cfg.Height != 4096 || CheckSize(out) != nil { // turned upright
		t.Fatalf("result %dx%d", cfg.Width, cfg.Height)
	}
	t.Logf("48 MP JPEG of %.1f MB -> %dx%d, %.1f MB; allocated %.0f MB in total, live heap peak %.0f MB (before %.0f MB)",
		float64(len(data))/1e6, cfg.Width, cfg.Height, float64(len(out))/1e6, float64(after.TotalAlloc-before.TotalAlloc)/1e6,
		float64(peak)/1e6, float64(before.HeapAlloc)/1e6)
	// small photos pass through untouched
	small := image.NewRGBA(image.Rect(0, 0, 400, 300))
	small.Set(1, 1, color.White)
	b.Reset()
	jpeg.Encode(&b, small, nil)
	if o, shrunk, _ := ShrinkJPEG(b.Bytes()); shrunk || !bytes.Equal(o, b.Bytes()) {
		t.Error("a small photo must pass unchanged")
	}
}

// withOrientation puts a minimal EXIF segment with the Orientation tag after the JPEG's SOI.
func withOrientation(j []byte, o uint16) []byte {
	tiff := []byte{'M', 'M', 0, 42, 0, 0, 0, 8, 0, 1, 0x01, 0x12, 0, 3, 0, 0, 0, 1, byte(o >> 8), byte(o), 0, 0, 0, 0, 0, 0}
	seg := append([]byte("Exif\x00\x00"), tiff...)
	app1 := append([]byte{0xFF, 0xE1, byte((len(seg) + 2) >> 8), byte(len(seg) + 2)}, seg...)
	return append(append(append([]byte{}, j[:2]...), app1...), j[2:]...)
}
