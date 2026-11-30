package main

// The crop editor: the photo inside a frame-shaped window, dragged into place and zoomed in
// the browser. The browser sends focus (0..1) and zoom; the server crops with the same maths
// (fillInto) when it renders for the panel.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/image/draw"
)

// GET /items/{id}/photo.jpg: the original, upright and at most 1600 px, for the editor.
func (s *Server) getPhoto(w http.ResponseWriter, r *http.Request) {
	it, err := s.db.Item(idParam(r))
	if err != nil || it.Kind != "image" {
		http.NotFound(w, r)
		return
	}
	cache := filepath.Join(s.cfg.Data, "thumbs", fmt.Sprintf("%d-1600.jpg", it.ID))
	if _, err := os.Stat(cache); err != nil {
		src, err := s.r.loadOriginal(it)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		b := src.Bounds()
		scale := 1600 / float64(max(b.Dx(), b.Dy()))
		if scale > 1 {
			scale = 1
		}
		dst := image.NewRGBA(image.Rect(0, 0, int(float64(b.Dx())*scale+0.5), int(float64(b.Dy())*scale+0.5)))
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
		var buf bytes.Buffer
		jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85})
		if err := writeAtomic(cache, buf.Bytes()); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, cache)
}

// cropParams: the item's settings with the editor's focus and zoom applied.
func cropParams(it *Item, r *http.Request) ImageParams {
	var p ImageParams
	json.Unmarshal(it.Params, &p)
	p.defaults()
	fx, err1 := strconv.ParseFloat(r.FormValue("focus_x"), 64)
	fy, err2 := strconv.ParseFloat(r.FormValue("focus_y"), 64)
	z, err3 := strconv.ParseFloat(r.FormValue("zoom"), 64)
	if err1 == nil && err2 == nil {
		// 0,0 would read as "unset" (centre), so keep a hair away from the corner
		p.FocusX, p.FocusY = clamp(fx, 0.0001, 1), clamp(fy, 0.0001, 1)
	}
	if err3 == nil {
		p.Zoom = clamp(z, 0.05, 5)
	}
	switch r.FormValue("fit") {
	case "fit":
		p.Fit = "fit"
	case "fill":
		p.Fit = "fill"
	}
	switch b := r.FormValue("background"); b {
	case "paper", "black", "blur":
		p.Background = b
	}
	return p
}

// POST /items/{id}/crop: save focus and zoom.
func (s *Server) postCrop(w http.ResponseWriter, r *http.Request) {
	it, err := s.db.Item(idParam(r))
	if err != nil || it.Kind != "image" {
		http.NotFound(w, r)
		return
	}
	params, _ := json.Marshal(cropParams(it, r))
	w.Header().Set("Content-Type", "application/json")
	if err := s.db.UpdateItem(it.ID, it.Name, params); err != nil {
		w.WriteHeader(500)
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	it.Params = params
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "version": s.r.Key(it, s.now())})
}

// POST /items/{id}/try: the panel's dithered view of a crop, without saving it.
func (s *Server) postTryCrop(w http.ResponseWriter, r *http.Request) {
	it, err := s.db.Item(idParam(r))
	if err != nil || it.Kind != "image" {
		http.NotFound(w, r)
		return
	}
	params, _ := json.Marshal(cropParams(it, r))
	png, err := s.r.PreviewPNG(&Item{ID: it.ID, Kind: "image", Params: params, Original: it.Original, OriginalSHA: it.OriginalSHA})
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Write(png)
}
