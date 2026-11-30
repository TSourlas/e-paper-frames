package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// RendererVersion is part of every cache key: bump it when the output of a renderer changes,
// so the frames pick up the new rendering.
const RendererVersion = "r1"

type HTMLParams struct {
	HTML       string `json:"html"`        // raw HTML, or
	URL        string `json:"url"`         // a page to load
	RefreshMin int    `json:"refresh_min"` // re-render a live page this often; 0 = once
	Dither     Dither `json:"dither"`
}

type Renderer struct {
	db        *DB
	dir       string // data directory
	workerURL string

	mu      sync.Mutex
	pending map[string]bool // HTML renders queued or running
	queue   chan htmlJob
	lastErr map[int64]string
}

type htmlJob struct {
	hash string
	item *Item
	p    HTMLParams
}

func NewRenderer(db *DB, dir, workerURL string) *Renderer {
	r := &Renderer{db: db, dir: dir, workerURL: workerURL, pending: map[string]bool{},
		queue: make(chan htmlJob, 16), lastErr: map[int64]string{}}
	for _, d := range []string{"cache", "originals", "thumbs", "firmware"} {
		os.MkdirAll(filepath.Join(dir, d), 0o750)
	}
	go r.htmlLoop() // one HTML render at a time
	return r
}

func (r *Renderer) cachePath(hash, ext string) string {
	return filepath.Join(r.dir, "cache", hash+ext)
}

// Key is the cache hash of an item as rendered at time now.
func (r *Renderer) Key(it *Item, now time.Time) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s", RendererVersion, it.Kind, it.Params, it.OriginalSHA)
	if it.Kind == "html" {
		var p HTMLParams
		json.Unmarshal(it.Params, &p)
		if p.RefreshMin > 0 {
			fmt.Fprintf(h, "\x00%d", now.Unix()/int64(p.RefreshMin*60)) // a new hash every interval
		}
	}
	if it.Kind == "text" {
		var p TextParams
		json.Unmarshal(it.Params, &p)
		if p.Background == "photo" && p.PhotoID > 0 {
			if ph, err := r.db.Item(p.PhotoID); err == nil {
				fmt.Fprintf(h, "\x00%s\x00%s", ph.OriginalSHA, ph.Params)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:24]
}

// Ensure returns the hash of a ready render of the item, rendering images and text now.
// HTML is queued; until it is ready, ok is false.
func (r *Renderer) Ensure(it *Item, now time.Time) (hash string, ok bool, err error) {
	hash = r.Key(it, now)
	if _, _, done := r.db.RenderSHA(hash); done {
		if _, err := os.Stat(r.cachePath(hash, ".bin")); err == nil {
			return hash, true, nil
		}
	}
	switch it.Kind {
	case "image", "text":
		ix, err := r.renderNow(it)
		if err != nil {
			return hash, false, err
		}
		return hash, true, r.store(hash, it.ID, ix)
	case "html":
		var p HTMLParams
		json.Unmarshal(it.Params, &p)
		r.mu.Lock()
		defer r.mu.Unlock()
		if !r.pending[hash] {
			select {
			case r.queue <- htmlJob{hash, it, p}:
				r.pending[hash] = true
				slog.Info("html render queued", "item", it.ID, "hash", hash)
			default:
				return hash, false, errors.New("render queue full")
			}
		}
		return hash, false, nil
	}
	return hash, false, fmt.Errorf("unknown item kind %q", it.Kind)
}

// Preview renders without storing (compose preview), or returns the cached PNG.
func (r *Renderer) PreviewPNG(it *Item) ([]byte, error) {
	if it.Kind == "html" {
		hash, ok, err := r.Ensure(it, time.Now())
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errPending
		}
		return os.ReadFile(r.cachePath(hash, ".png"))
	}
	ix, err := r.renderNow(it)
	if err != nil {
		return nil, err
	}
	return ix.PreviewPNG(), nil
}

var errPending = errors.New("render in progress")

func (r *Renderer) renderNow(it *Item) (*Indexed, error) {
	t0 := time.Now()
	defer func() { slog.Info("rendered", "item", it.ID, "kind", it.Kind, "ms", time.Since(t0).Milliseconds()) }()
	switch it.Kind {
	case "image":
		var p ImageParams
		json.Unmarshal(it.Params, &p)
		src, err := r.loadOriginal(it)
		if err != nil {
			return nil, err
		}
		p.defaults()
		return DitherImage(Compose(src, p), p.Dither), nil
	case "text":
		var p TextParams
		json.Unmarshal(it.Params, &p)
		var bg *image.RGBA
		if p.Background == "photo" && p.PhotoID > 0 {
			ph, err := r.db.Item(p.PhotoID)
			if err != nil {
				return nil, fmt.Errorf("background photo: %w", err)
			}
			src, err := r.loadOriginal(ph)
			if err != nil {
				return nil, err
			}
			var ip ImageParams
			json.Unmarshal(ph.Params, &ip)
			bg = Compose(src, ip)
		}
		return RenderText(p, bg), nil
	}
	return nil, fmt.Errorf("cannot render %q now", it.Kind)
}

func (r *Renderer) loadOriginal(it *Item) (image.Image, error) {
	data, err := os.ReadFile(filepath.Join(r.dir, "originals", it.Original))
	if err != nil {
		return nil, err
	}
	return DecodePhoto(data)
}

func (r *Renderer) store(hash string, item int64, ix *Indexed) error {
	bin := ix.Pack()
	if err := writeAtomic(r.cachePath(hash, ".bin"), bin); err != nil {
		return err
	}
	if err := writeAtomic(r.cachePath(hash, ".png"), ix.PreviewPNG()); err != nil {
		return err
	}
	sum := sha256.Sum256(bin)
	return r.db.SaveRender(hash, item, hex.EncodeToString(sum[:]))
}

func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------------------------------------------------------------- HTML via the render worker

func (r *Renderer) htmlLoop() {
	for job := range r.queue {
		err := r.renderHTML(job)
		r.mu.Lock()
		delete(r.pending, job.hash)
		if err != nil {
			r.lastErr[job.item.ID] = err.Error()
		} else {
			delete(r.lastErr, job.item.ID)
		}
		r.mu.Unlock()
		if err != nil {
			slog.Error("html render failed", "item", job.item.ID, "err", err)
		}
	}
}

func (r *Renderer) LastError(item int64) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastErr[item]
}

func (r *Renderer) renderHTML(job htmlJob) error {
	t0 := time.Now()
	body, _ := json.Marshal(map[string]string{"html": job.p.HTML, "url": job.p.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", r.workerURL+"/render", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("render worker: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != 200 {
		return fmt.Errorf("render worker: %s", strings.TrimSpace(string(data)))
	}
	shot, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("screenshot: %w", err)
	}
	canvas := Compose(shot, ImageParams{Fit: "fill", Saturation: 1.15, Contrast: 1.05})
	if err := r.store(job.hash, job.item.ID, DitherImage(canvas, job.p.Dither)); err != nil {
		return err
	}
	slog.Info("html rendered", "item", job.item.ID, "hash", job.hash, "ms", time.Since(t0).Milliseconds(),
		"worker_peak_mb", resp.Header.Get("X-Peak-MB"))
	return nil
}
