package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

var tmpl = template.Must(template.New("").Funcs(template.FuncMap{
	"mul100":  func(v float64) float64 { return v * 100 },
	"kb":      func(n int64) string { return fmt.Sprintf("%d KB", n/1024) },
	"battery": batteryIcon,
	"signal":  signalIcon,
}).ParseFS(templateFS, "templates/*.html"))

const sessionCookie = "frames_session"

// ---------------------------------------------------------------- sessions

func (s *Server) sign(exp int64) string {
	m := hmac.New(sha256.New, []byte(s.cfg.SessionKey))
	fmt.Fprintf(m, "%d", exp)
	return fmt.Sprintf("%d.%s", exp, hex.EncodeToString(m.Sum(nil)))
}

func (s *Server) loggedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	exp, _ := strconv.ParseInt(strings.SplitN(c.Value, ".", 2)[0], 10, 64)
	if exp < time.Now().Unix() {
		return false
	}
	return hmac.Equal([]byte(c.Value), []byte(s.sign(exp)))
}

func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.FileServerFS(staticFS))
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) { tmpl.ExecuteTemplate(w, "login", nil) })
	mux.HandleFunc("POST /login", s.handleLogin)
	mux.HandleFunc("POST /logout", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})

	auth := http.NewServeMux()
	auth.HandleFunc("GET /{$}", s.pageOverview)
	auth.HandleFunc("GET /frames", s.pageDashboard)
	auth.HandleFunc("GET /pictures", s.pagePictures)
	auth.HandleFunc("POST /pictures/back", s.postBackToRotation)
	auth.HandleFunc("POST /pictures/stop", s.postPictureStop)
	auth.HandleFunc("POST /pictures/order", s.postPictureOrder)
	auth.HandleFunc("POST /pictures/{id}/next", s.postPictureNext)
	auth.HandleFunc("POST /send/photo", s.postSendPhoto)
	auth.HandleFunc("POST /send/text", s.postSendText)
	auth.HandleFunc("POST /send/text/preview", s.postSendTextPreview)
	auth.HandleFunc("POST /pictures/{id}/remove", s.postPictureRemove)
	auth.HandleFunc("POST /pictures/{id}/show", s.postPictureShow)
	auth.HandleFunc("GET /more", s.pageMore)
	auth.HandleFunc("GET /library", s.pageLibrary)
	auth.HandleFunc("POST /items/image", s.postImage)
	auth.HandleFunc("POST /items/text", s.postText)
	auth.HandleFunc("POST /items/html", s.postHTML)
	auth.HandleFunc("POST /compose/text", s.postComposeText)
	auth.HandleFunc("GET /items/{id}", s.pageItem)
	auth.HandleFunc("GET /items/{id}/preview.png", s.getPreview)
	auth.HandleFunc("GET /items/{id}/photo.jpg", s.getPhoto)
	auth.HandleFunc("POST /pictures/time", s.postPictureTime)
	auth.HandleFunc("POST /items/{id}/crop", s.postCrop)
	auth.HandleFunc("POST /items/{id}/try", s.postTryCrop)
	auth.HandleFunc("POST /items/{id}/update", s.postItemUpdate)
	auth.HandleFunc("POST /items/{id}/delete", s.postItemDelete)
	auth.HandleFunc("POST /items/{id}/pin", s.postPin)
	auth.HandleFunc("POST /items/{id}/override", s.postOverride)
	auth.HandleFunc("POST /items/{id}/slideshow", s.postAddSlide)
	auth.HandleFunc("GET /render/{file}", s.getRenderPNG)
	auth.HandleFunc("GET /channel", s.pageChannel)
	auth.HandleFunc("POST /channel/slides", s.postSlides)
	auth.HandleFunc("POST /channel/mode", s.postMode)
	auth.HandleFunc("POST /channel/override/cancel", s.postCancelOverride)
	auth.HandleFunc("POST /channel/schedule", s.postSchedule)
	auth.HandleFunc("POST /channel/schedule/{id}/delete", s.postScheduleDelete)
	auth.HandleFunc("POST /channel/quiet", s.postQuiet)
	auth.HandleFunc("GET /history", s.pageHistory)
	auth.HandleFunc("GET /firmware", s.pageFirmware)
	auth.HandleFunc("POST /firmware", s.postFirmware)
	auth.HandleFunc("POST /frames/{id}/fw", s.postFwTarget)
	auth.HandleFunc("POST /frames/{id}/accept", s.postAccept)
	auth.HandleFunc("POST /frames/{id}/reject", s.postReject)
	auth.HandleFunc("POST /frames/{id}/rename", s.postRename)
	auth.HandleFunc("POST /frames/{id}/delete", s.postDeleteFrame)
	auth.HandleFunc("GET /frames/{id}/settings", s.pageFrameSettings)
	auth.HandleFunc("POST /frames/{id}/settings", s.postFrameSettings)
	auth.HandleFunc("GET /notifications", s.pageNotifications)
	auth.HandleFunc("POST /notifications/test", s.postTestEmail)

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !s.loggedIn(r) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		// cross-site form posts: the cookie is SameSite=Strict, and the Origin must match too
		if r.Method == http.MethodPost {
			if o := r.Header.Get("Origin"); o != "" {
				if u, err := url.Parse(o); err != nil || u.Host != r.Host {
					http.Error(w, "cross-origin request refused", http.StatusForbidden)
					return
				}
			}
		}
		auth.ServeHTTP(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.limits.allow("login:"+r.RemoteAddr, 5, time.Minute) {
		http.Error(w, "too many attempts, wait a minute", http.StatusTooManyRequests)
		return
	}
	a := sha256.Sum256([]byte(r.FormValue("password")))
	b := sha256.Sum256([]byte(s.cfg.AdminPassword))
	if s.cfg.AdminPassword == "" || subtle.ConstantTimeCompare(a[:], b[:]) != 1 {
		slog.Warn("admin login failed", "from", r.RemoteAddr)
		w.WriteHeader(http.StatusUnauthorized)
		tmpl.ExecuteTemplate(w, "login", map[string]string{"Err": "Wrong password."})
		return
	}
	exp := time.Now().Add(30 * 24 * time.Hour).Unix()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: s.sign(exp), Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Expires: time.Unix(exp, 0)})
	slog.Info("admin login", "from", r.RemoteAddr)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ---------------------------------------------------------------- helpers

type page map[string]any

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, p page) {
	if f := r.URL.Query().Get("ok"); f != "" {
		p["Flash"] = f
	}
	if e := r.URL.Query().Get("err"); e != "" {
		p["Err"] = e
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(w, name, p); err != nil {
		slog.Error("template", "name", name, "err", err)
	}
}

func back(w http.ResponseWriter, r *http.Request, to, ok string, err error) {
	q := url.Values{}
	if err != nil {
		q.Set("err", err.Error())
		slog.Error("admin action", "path", r.URL.Path, "err", err)
	} else if ok != "" {
		q.Set("ok", ok)
	}
	if len(q) > 0 {
		to += "?" + q.Encode()
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func idParam(r *http.Request) int64 {
	n, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return n
}

func ago(unix int64) string {
	if unix == 0 {
		return "never"
	}
	d := time.Since(time.Unix(unix, 0))
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%.1f h ago", d.Hours())
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}

func (s *Server) itemName(id int64) string {
	if id == 0 {
		return ""
	}
	if it, err := s.db.Item(id); err == nil {
		return it.Name
	}
	return fmt.Sprintf("item %d (deleted)", id)
}

// nextInfo fills the "next picture" line: name, clock time, unix time (for the countdown)
// and a note when quiet hours will hold the change back.
func (s *Server) nextInfo(ch Channel, p page) {
	now := s.now()
	at, item, ok := s.nextChange(ch, now)
	if !ok {
		return
	}
	p["NextName"] = s.itemName(item)
	p["NextAt"] = at.In(s.loc).Format("15:04")
	p["NextUnix"] = at.Unix()
	p["NextIn"] = untilLabel(at.Sub(now))
	if inQuiet(ch, at) {
		p["NextQuiet"] = true
	}
}

func untilLabel(d time.Duration) string {
	m := int(d.Round(time.Minute).Minutes())
	switch {
	case m < 1:
		return "under a minute"
	case m < 60:
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

func (s *Server) nowSummary() (Channel, Resolved, string, string) {
	ch, _ := s.db.Channel("main")
	now := s.now()
	res, _ := s.resolve(ch, now)
	src := map[string]string{"override": "override", "schedule": "schedule", "pin": "pinned", "slideshow": "slideshow", "none": "nothing to show"}[res.Source]
	if inQuiet(ch, now) {
		src += " (quiet hours: no redraws)"
	}
	until := ""
	if !res.Until.IsZero() {
		until = res.Until.In(s.loc).Format("Mon 15:04")
	}
	return ch, res, src, until
}

// ---------------------------------------------------------------- pages

func (s *Server) pageDashboard(w http.ResponseWriter, r *http.Request) {
	frames, _ := s.db.Frames()
	ch, res, src, until := s.nowSummary()
	var cards []FrameCard
	type pv struct{ ID, Name, Hw, Ago, Status string }
	var pending []pv
	var active []Frame
	for i := range frames {
		f := &frames[i]
		if f.Status != "active" {
			hw := f.HwID
			if len(hw) == 12 {
				hw = strings.ToUpper(hw[8:])
			}
			pending = append(pending, pv{f.ID, f.Name, hw, ago(f.Requested), f.Status})
			continue
		}
		active = append(active, *f)
		cards = append(cards, s.frameCard(f))
	}
	p := page{"Page": "Frames", "Frames": cards, "Pending": pending, "Active": active, "Channel": ch, "NowSource": src,
		"NowName": s.itemName(res.Item), "NowUntil": until, "Now": s.now().Format("15:04:05")}
	s.nextInfo(ch, p)
	s.render(w, r, "dashboard", p)
}

func inkNames() []string {
	var n []string
	for _, k := range Inks {
		n = append(n, k.Name)
	}
	return n
}

func (s *Server) pageLibrary(w http.ResponseWriter, r *http.Request) {
	items, _ := s.db.Items("")
	photos, _ := s.db.Items("image")
	s.render(w, r, "library", page{"Page": "Library", "Items": items, "Photos": photos, "Inks": inkNames()})
}

func (s *Server) pageItem(w http.ResponseWriter, r *http.Request) {
	it, err := s.db.Item(idParam(r))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	p := page{"Page": "Library", "Item": it, "Inks": inkNames(), "Version": s.r.Key(it, s.now()),
		"Sizes": map[string]string{"s": "Small", "m": "Medium", "l": "Large"}, "RenderErr": s.r.LastError(it.ID)}
	switch it.Kind {
	case "image":
		var ip ImageParams
		json.Unmarshal(it.Params, &ip)
		ip.defaults()
		p["Img"] = ip
		p["Page"] = "Pictures"
		if r.URL.Query().Get("send") != "" { // a one-off: crop, then send instead of save
			p["Send"] = true
			p["SendTo"] = r.URL.Query().Get("to")
			p["Targets"] = s.targets()
			p["Until"] = changeLabel(s.now(), s.db.RotationMinute("main"))
		}
		s.render(w, r, "crop", p)
		return
	case "text":
		var tp TextParams
		json.Unmarshal(it.Params, &tp)
		p["Txt"] = tp
		photos, _ := s.db.Items("image")
		p["Photos"] = photos
	case "html":
		var hp HTMLParams
		json.Unmarshal(it.Params, &hp)
		p["HTML"] = hp
	}
	s.render(w, r, "item", p)
}

func (s *Server) getPreview(w http.ResponseWriter, r *http.Request) {
	it, err := s.db.Item(idParam(r))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	hash, ok, err := s.r.Ensure(it, s.now())
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if !ok {
		http.Error(w, "rendering", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeFile(w, r, s.r.cachePath(hash, ".png"))
}

func (s *Server) getRenderPNG(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSuffix(r.PathValue("file"), ".png")
	if !reHash.MatchString(hash) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, s.r.cachePath(hash, ".png"))
}

// ---------------------------------------------------------------- creating items

func (s *Server) postImage(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		back(w, r, "/library", "", fmt.Errorf("upload: %w", err))
		return
	}
	files := r.MultipartForm.File["file"]
	if len(files) == 0 {
		back(w, r, "/library", "", errors.New("choose a photo"))
		return
	}
	var added []int64
	for _, fh := range files {
		if fh.Size > 30<<20 {
			back(w, r, "/library", "", fmt.Errorf("%s is over 30 MB", fh.Filename))
			return
		}
		f, err := fh.Open()
		if err != nil {
			back(w, r, "/library", "", err)
			return
		}
		data, err := io.ReadAll(io.LimitReader(f, 30<<20))
		f.Close()
		if err != nil {
			back(w, r, "/library", "", err)
			return
		}
		id, err := s.addImage(fh.Filename, data)
		if err != nil {
			back(w, r, "/library", "", fmt.Errorf("%s: %w", fh.Filename, err))
			return
		}
		added = append(added, id)
	}
	if r.FormValue("slideshow") != "" {
		slides, _ := s.db.Slides("main")
		for _, id := range added {
			slides = append(slides, Slide{Item: id, DurationS: 20 * 60})
		}
		if err := s.saveRotation("main", slides); err != nil {
			back(w, r, "/library", "", err)
			return
		}
	}
	if r.FormValue("back") == "/pictures" {
		if len(added) == 1 { // one photo: straight into the crop editor
			back(w, r, fmt.Sprintf("/items/%d", added[0]), "Added to the rotation. Drag it into place.", nil)
			return
		}
		back(w, r, "/pictures", fmt.Sprintf("Added %d to the rotation.", len(added)), nil)
		return
	}
	if len(added) == 1 {
		back(w, r, fmt.Sprintf("/items/%d", added[0]), "Uploaded.", nil)
		return
	}
	back(w, r, "/library", fmt.Sprintf("Uploaded %d photos.", len(added)), nil)
}

func (s *Server) addImage(filename string, data []byte) (int64, error) {
	data, shrunk, err := ShrinkJPEG(data) // big phone photos: kept at 4096 px instead of refused
	if err != nil {
		return 0, err
	}
	if shrunk {
		slog.Info("photo shrunk to 4096 px", "file", filename, "bytes", len(data))
	}
	if err := CheckSize(data); err != nil {
		return 0, err
	}
	img, err := DecodePhoto(data)
	if err != nil {
		return 0, fmt.Errorf("not a photo I can read: %w", err)
	}
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" || len(ext) > 6 {
		ext = ".img"
	}
	orig := sha[:20] + ext
	if err := writeAtomic(filepath.Join(s.cfg.Data, "originals", orig), data); err != nil {
		return 0, err
	}
	name := strings.TrimSuffix(filepath.Base(filename), filepath.Ext(filename))
	if name == "" {
		name = "photo"
	}
	p := ImageParams{}
	if b := img.Bounds(); float64(b.Dy()) > float64(b.Dx())*1.05 {
		p.Fit = "fit" // portrait: the whole photo on paper; cropping it to 5:3 would lose most of it
	}
	p.defaults()
	params, _ := json.Marshal(p)
	it := &Item{Kind: "image", Name: name, Params: params, Original: orig, OriginalSHA: sha}
	if err := s.db.AddItem(it); err != nil {
		return 0, err
	}
	writeAtomic(filepath.Join(s.cfg.Data, "thumbs", fmt.Sprintf("%d.jpg", it.ID)), MakeThumb(img))
	slog.Info("image added", "item", it.ID, "name", name, "bytes", len(data))
	return it.ID, nil
}

func (s *Server) textParamsFromForm(r *http.Request, old *TextParams) TextParams {
	p := TextParams{
		Title: strings.TrimSpace(r.FormValue("title")), Body: strings.TrimSpace(r.FormValue("body")),
		Size: r.FormValue("size"), Background: r.FormValue("background"), TextInk: r.FormValue("text_ink"),
		From: strings.TrimSpace(r.FormValue("from")), ShowDate: r.FormValue("show_date") != "", Align: r.FormValue("align"),
	}
	p.PhotoID, _ = strconv.ParseInt(r.FormValue("photo_id"), 10, 64)
	if old != nil && old.Date != "" {
		p.Date = old.Date // the date a message was written stays with it
	} else {
		p.Date = todayLabel(s.now())
	}
	return p
}

func (s *Server) postText(w http.ResponseWriter, r *http.Request) {
	p := s.textParamsFromForm(r, nil)
	if p.Title == "" && p.Body == "" {
		back(w, r, "/library", "", errors.New("write a title or a message"))
		return
	}
	name := p.Title
	if name == "" {
		name = p.Body
	}
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40]) + "…"
	}
	params, _ := json.Marshal(p)
	it := &Item{Kind: "text", Name: name, Params: params}
	if err := s.db.AddItem(it); err != nil {
		back(w, r, "/library", "", err)
		return
	}
	back(w, r, fmt.Sprintf("/items/%d", it.ID), "Saved. Show it with the buttons on the right.", nil)
}

func (s *Server) postComposeText(w http.ResponseWriter, r *http.Request) {
	p := s.textParamsFromForm(r, nil)
	params, _ := json.Marshal(p)
	png, err := s.r.PreviewPNG(&Item{Kind: "text", Params: params})
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Write(png)
}

func htmlParamsFromForm(r *http.Request) (HTMLParams, error) {
	p := HTMLParams{HTML: r.FormValue("html"), URL: strings.TrimSpace(r.FormValue("url"))}
	p.RefreshMin, _ = strconv.Atoi(r.FormValue("refresh_min"))
	if p.RefreshMin < 0 {
		p.RefreshMin = 0
	}
	if p.RefreshMin > 0 && p.RefreshMin < 5 {
		p.RefreshMin = 5 // a redraw takes 30 s and frames redraw at most every 3 min
	}
	if p.URL != "" {
		u, err := url.Parse(p.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return p, errors.New("the URL must start with http:// or https://")
		}
	} else if strings.TrimSpace(p.HTML) == "" {
		return p, errors.New("give a URL or some HTML")
	}
	return p, nil
}

func (s *Server) postHTML(w http.ResponseWriter, r *http.Request) {
	p, err := htmlParamsFromForm(r)
	if err != nil {
		back(w, r, "/library", "", err)
		return
	}
	params, _ := json.Marshal(p)
	it := &Item{Kind: "html", Name: strings.TrimSpace(r.FormValue("name")), Params: params}
	if it.Name == "" {
		it.Name = "web page"
	}
	if err := s.db.AddItem(it); err != nil {
		back(w, r, "/library", "", err)
		return
	}
	s.r.Ensure(it, s.now()) // start rendering now
	back(w, r, fmt.Sprintf("/items/%d", it.ID), "Saved. Rendering takes up to 30 s: reload to see it.", nil)
}

func (s *Server) postItemUpdate(w http.ResponseWriter, r *http.Request) {
	it, err := s.db.Item(idParam(r))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	to := fmt.Sprintf("/items/%d", it.ID)
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = it.Name
	}
	var params []byte
	switch it.Kind {
	case "image":
		// start from what is saved: the crop editor owns focus and zoom, this form the rest
		var p ImageParams
		json.Unmarshal(it.Params, &p)
		p.defaults()
		if v := r.FormValue("fit"); v != "" {
			p.Fit = v
		}
		if v := r.FormValue("dither"); v != "" {
			p.Dither = Dither(v)
		}
		if v, err := strconv.ParseFloat(r.FormValue("focus_x"), 64); err == nil {
			p.FocusX = clamp(v/100, 0.0001, 1)
		}
		if v, err := strconv.ParseFloat(r.FormValue("focus_y"), 64); err == nil {
			p.FocusY = clamp(v/100, 0.0001, 1)
		}
		if v, err := strconv.ParseFloat(r.FormValue("saturation"), 64); err == nil {
			p.Saturation = clamp(v, 0.01, 3)
		}
		if v, err := strconv.ParseFloat(r.FormValue("contrast"), 64); err == nil {
			p.Contrast = clamp(v, 0.5, 2)
		}
		if v, err := strconv.ParseFloat(r.FormValue("brightness"), 64); err == nil {
			p.Brightness = clamp(v, -0.3, 0.3)
		}
		params, _ = json.Marshal(p)
	case "text":
		var old TextParams
		json.Unmarshal(it.Params, &old)
		params, _ = json.Marshal(s.textParamsFromForm(r, &old))
	case "html":
		p, err := htmlParamsFromForm(r)
		if err != nil {
			back(w, r, to, "", err)
			return
		}
		params, _ = json.Marshal(p)
	}
	err = s.db.UpdateItem(it.ID, name, params)
	if err == nil && it.Kind == "html" {
		it.Params = params
		s.r.Ensure(it, s.now())
	}
	if r.FormValue("send") != "" { // a one-off being sent: back to the editor in send mode
		q := url.Values{"send": {"1"}, "to": {r.FormValue("to")}, "ok": {"Saved. Send it when it looks right."}}
		if err != nil {
			q.Del("ok")
			q.Set("err", err.Error())
		}
		http.Redirect(w, r, to+"?"+q.Encode(), http.StatusSeeOther)
		return
	}
	back(w, r, to, "Saved.", err)
}

func (s *Server) postItemDelete(w http.ResponseWriter, r *http.Request) {
	err := s.db.DeleteItem(idParam(r))
	if r.FormValue("back") == "/pictures" { // a one-off photo given up before sending
		back(w, r, "/pictures", "Discarded.", err)
		return
	}
	back(w, r, "/library", "Deleted.", err)
}

func (s *Server) postPin(w http.ResponseWriter, r *http.Request) {
	id := idParam(r)
	s.db.CancelOverrides("main")
	err := s.db.SetPin("main", id)
	back(w, r, fmt.Sprintf("/items/%d", id), "Pinned: the frames show this within about a minute, until you change it.", err)
}

func (s *Server) postOverride(w http.ResponseWriter, r *http.Request) {
	id := idParam(r)
	m, _ := strconv.Atoi(r.FormValue("minutes"))
	if m < 1 || m > 7*24*60 {
		back(w, r, fmt.Sprintf("/items/%d", id), "", errors.New("minutes must be 1 to 10080"))
		return
	}
	now := s.now()
	err := s.db.AddOverride("main", "", id, now, now.Add(time.Duration(m)*time.Minute))
	back(w, r, fmt.Sprintf("/items/%d", id), fmt.Sprintf("Showing for %d minutes, then back to what was before.", m), err)
}

func (s *Server) postAddSlide(w http.ResponseWriter, r *http.Request) {
	id := idParam(r)
	m, _ := strconv.Atoi(r.FormValue("minutes"))
	if m < 1 {
		m = 20
	}
	slides, _ := s.db.Slides("main")
	slides = append(slides, Slide{Item: id, DurationS: m * 60})
	err := s.saveRotation("main", slides)
	back(w, r, fmt.Sprintf("/items/%d", id), "Added to the slideshow.", err)
}

// ---------------------------------------------------------------- channel

var dayNames = []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

func hhmm(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) }

func parseHHMM(s string) (int, error) {
	var h, m int
	if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d:%d", &h, &m); err != nil || h < 0 || h > 24 || m < 0 || m > 59 || h*60+m > 1440 {
		return 0, fmt.Errorf("time %q: use HH:MM", s)
	}
	return h*60 + m, nil
}

func (s *Server) pageChannel(w http.ResponseWriter, r *http.Request) {
	ch, res, src, until := s.nowSummary()
	slides, _ := s.db.Slides("main")
	type sv struct {
		Item    int64
		Name    string
		Minutes int
	}
	var svs []sv
	for _, sl := range slides {
		svs = append(svs, sv{sl.Item, s.itemName(sl.Item), sl.DurationS / 60})
	}
	scheds, _ := s.db.Schedules("main")
	type schv struct {
		ID                     int64
		Name, Days, Start, End string
	}
	var schs []schv
	for _, sc := range scheds {
		var ds []string
		for i, d := range dayNames {
			if sc.Days&(1<<i) != 0 {
				ds = append(ds, d)
			}
		}
		days := strings.Join(ds, " ")
		if sc.Days == 127 {
			days = "every day"
		}
		schs = append(schs, schv{sc.ID, s.itemName(sc.Item), days, hhmm(sc.StartMin), hhmm(sc.EndMin)})
	}
	items, _ := s.db.Items("")
	qs, qe := "23:00", "07:00"
	if ch.QuietStart >= 0 {
		qs, qe = hhmm(ch.QuietStart), hhmm(ch.QuietEnd)
	}
	p := page{"Page": "Channel", "Channel": ch, "NowSource": src, "NowName": s.itemName(res.Item), "NowUntil": until,
		"Override": res.Source == "override", "Slides": svs, "Schedules": schs, "AllItems": items, "DayNames": dayNames,
		"QuietStart": qs, "QuietEnd": qe}
	s.nextInfo(ch, p)
	s.render(w, r, "channel", p)
}

func (s *Server) postSlides(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	items, mins := r.Form["item"], r.Form["minutes"]
	var slides []Slide
	for i := range items {
		id, _ := strconv.ParseInt(items[i], 10, 64)
		m := 20
		if i < len(mins) {
			m, _ = strconv.Atoi(mins[i])
		}
		if id > 0 && m > 0 {
			slides = append(slides, Slide{Item: id, DurationS: m * 60})
		}
	}
	err := s.saveRotation("main", slides)
	back(w, r, "/channel", "Slideshow saved; it starts again from the top.", err)
}

func (s *Server) postMode(w http.ResponseWriter, r *http.Request) {
	err := s.db.SetSlideshowMode("main")
	back(w, r, "/channel", "Back to the slideshow.", err)
}

func (s *Server) postCancelOverride(w http.ResponseWriter, r *http.Request) {
	err := s.db.CancelOverrides("main")
	back(w, r, "/channel", "Override ended.", err)
}

func (s *Server) postSchedule(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	sc := Schedule{Channel: "main"}
	sc.Item, _ = strconv.ParseInt(r.FormValue("item"), 10, 64)
	for _, d := range r.Form["day"] {
		n, _ := strconv.Atoi(d)
		if n >= 0 && n < 7 {
			sc.Days |= 1 << n
		}
	}
	var err error
	if sc.StartMin, err = parseHHMM(r.FormValue("start")); err == nil {
		sc.EndMin, err = parseHHMM(r.FormValue("end"))
	}
	if err == nil && (sc.Days == 0 || sc.Item == 0 || sc.StartMin == sc.EndMin) {
		err = errors.New("pick an item, at least one day and a time window")
	}
	if err == nil {
		err = s.db.AddSchedule(sc)
	}
	back(w, r, "/channel", "Rule added.", err)
}

func (s *Server) postScheduleDelete(w http.ResponseWriter, r *http.Request) {
	err := s.db.DeleteSchedule(idParam(r))
	back(w, r, "/channel", "Rule deleted.", err)
}

func (s *Server) postQuiet(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("on") == "" {
		back(w, r, "/channel", "Quiet hours off.", s.db.SetQuiet("main", -1, -1))
		return
	}
	a, err := parseHHMM(r.FormValue("start"))
	b, err2 := parseHHMM(r.FormValue("end"))
	if err == nil {
		err = err2
	}
	if err == nil {
		err = s.db.SetQuiet("main", a, b)
	}
	back(w, r, "/channel", "Quiet hours saved.", err)
}

// ---------------------------------------------------------------- history, firmware

func (s *Server) pageHistory(w http.ResponseWriter, r *http.Request) {
	rows, _ := s.db.History(200)
	type hv struct {
		HistoryRow
		When string
	}
	var out []hv
	for _, h := range rows {
		out = append(out, hv{h, time.Unix(h.At, 0).In(s.loc).Format("Mon 02 Jan 15:04")})
	}
	s.render(w, r, "history", page{"Page": "History", "Rows": out})
}

func (s *Server) pageFirmware(w http.ResponseWriter, r *http.Request) {
	fws, _ := s.db.Firmwares()
	frames, _ := s.db.Frames()
	type fv struct{ ID, Name, Running, Target string }
	var fs []fv
	for _, f := range frames {
		s.mu.Lock()
		run := s.status(f.ID).FW
		s.mu.Unlock()
		fs = append(fs, fv{f.ID, f.Name, run, f.FwTarget})
	}
	s.render(w, r, "firmware", page{"Page": "Firmware", "Firmwares": fws, "Frames": fs})
}

func (s *Server) postFirmware(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		back(w, r, "/firmware", "", err)
		return
	}
	ver := strings.TrimSpace(r.FormValue("version"))
	if !reVer.MatchString(ver) {
		back(w, r, "/firmware", "", errors.New("version: letters, digits, . _ - only"))
		return
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		back(w, r, "/firmware", "", err)
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4<<20))
	if err != nil {
		back(w, r, "/firmware", "", err)
		return
	}
	// an ESP32 app image starts with 0xE9; anything else is not a firmware.bin
	if len(data) < 1024 || data[0] != 0xE9 || len(data) > 3<<20 {
		back(w, r, "/firmware", "", errors.New("that is not an ESP32 app image (firmware.bin, under 3 MB)"))
		return
	}
	if err := writeAtomic(filepath.Join(s.cfg.Data, "firmware", ver+".bin"), data); err != nil {
		back(w, r, "/firmware", "", err)
		return
	}
	sum := sha256.Sum256(data)
	err = s.db.AddFirmware(Firmware{Version: ver, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)), Note: r.FormValue("note")})
	back(w, r, "/firmware", "Firmware "+ver+" uploaded. Set it as a frame's target to update it.", err)
}

func (s *Server) postFwTarget(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v := r.FormValue("version")
	if v != "" {
		if _, err := s.db.FirmwareByVersion(v); err != nil {
			back(w, r, "/firmware", "", errors.New("unknown version"))
			return
		}
	}
	err := s.db.SetFwTarget(id, v)
	msg := id + " will be left alone."
	if v != "" {
		msg = id + " will update to " + v + " on its next check."
	}
	back(w, r, "/firmware", msg, err)
}

// ---------------------------------------------------------------- frames joining

func (s *Server) postAccept(w http.ResponseWriter, r *http.Request) {
	id, as := r.PathValue("id"), r.FormValue("as")
	err := s.db.Accept(id, as)
	if err == nil { // a newly accepted frame: its owner gets the welcome email at its first check-in
		target := id
		if as != "" {
			target = as
		}
		s.db.ResetWelcome(target)
	}
	msg := id + " accepted: it gets its first picture within a minute."
	if as != "" && as != id {
		msg = "The new frame now is " + as + " (same name, history and settings)."
		s.mu.Lock()
		delete(s.statuses, id)
		s.mu.Unlock()
	}
	if err == nil {
		slog.Info("frame accepted", "frame", id, "as", as)
	}
	back(w, r, "/", msg, err)
}

func (s *Server) postReject(w http.ResponseWriter, r *http.Request) {
	err := s.db.Reject(r.PathValue("id"))
	back(w, r, "/", "Rejected. It will not be served, and can be removed below.", err)
}

func (s *Server) postRename(w http.ResponseWriter, r *http.Request) {
	name := cleanName(r.FormValue("name"))
	if name == "" {
		back(w, r, "/", "", errors.New("give a name"))
		return
	}
	back(w, r, "/", "Renamed.", s.db.RenameFrame(r.PathValue("id"), name))
}

func (s *Server) postDeleteFrame(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.db.DeleteFrame(id)
	s.mu.Lock()
	delete(s.statuses, id)
	s.mu.Unlock()
	back(w, r, "/", id+" removed. If it is still on, it will ask to join again.", err)
}

var _ = os.ReadFile
