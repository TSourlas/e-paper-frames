package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCropEditorEndpoints(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 1, 10, 0, 0, 0, loc)}
	s, db, _ := newTestServer(t, clock)
	s.cfg.SessionKey = strings.Repeat("k", 40)
	// a 1200x900 photo: left half red, right half blue
	src := image.NewRGBA(image.Rect(0, 0, 1200, 900))
	for y := 0; y < 900; y++ {
		for x := 0; x < 1200; x++ {
			c := color.RGBA{200, 30, 30, 255}
			if x >= 600 {
				c = color.RGBA{30, 60, 200, 255}
			}
			src.Set(x, y, c)
		}
	}
	var jb bytes.Buffer
	jpeg.Encode(&jb, src, &jpeg.Options{Quality: 90})
	id, err := s.addImage("halves.jpg", jb.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	h := s.AdminHandler()
	cookie := &http.Cookie{Name: sessionCookie, Value: s.sign(time.Now().Add(time.Hour).Unix())}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	base := "/items/" + itoaT(int(id))
	if w := do("GET", base, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `id="vp"`) {
		t.Fatalf("editor page: %d", w.Code)
	}
	if w := do("GET", base+"/photo.jpg", ""); w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("photo: %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	// zoom 2, all the way left: the crop sees only the red half
	w := do("POST", base+"/try", "focus_x=0&focus_y=0.5&zoom=2")
	img, err := png.Decode(w.Body)
	if err != nil || img.Bounds().Dx() != 800 || img.Bounds().Dy() != 480 {
		t.Fatalf("try: %v %v", err, img)
	}
	red := 0
	for x := 0; x < 800; x += 10 {
		r, g, b, _ := img.At(x, 240).RGBA()
		if r > g && r > b {
			red++
		}
	}
	if red < 70 {
		t.Errorf("left crop at zoom 2 should be red across: %d of 80 samples", red)
	}
	// saving keeps colour settings and stores focus/zoom
	w = do("POST", base+"/crop", "focus_x=0.25&focus_y=0.75&zoom=1.6")
	var res map[string]any
	json.Unmarshal(w.Body.Bytes(), &res)
	if res["ok"] != true {
		t.Fatalf("crop: %s", w.Body.String())
	}
	it, _ := db.Item(id)
	var p ImageParams
	json.Unmarshal(it.Params, &p)
	if p.FocusX != 0.25 || p.FocusY != 0.75 || p.Zoom != 1.6 || p.Saturation != 1.35 {
		t.Errorf("saved params: %+v", p)
	}
	// the other settings form keeps the crop
	do("POST", base+"/update", "name=halves&saturation=1.2&contrast=1.1&brightness=0&dither=atkinson")
	it, _ = db.Item(id)
	json.Unmarshal(it.Params, &p)
	if p.FocusX != 0.25 || p.Zoom != 1.6 || p.Saturation != 1.2 || p.Dither != Atkinson {
		t.Errorf("after settings form: %+v", p)
	}
}
