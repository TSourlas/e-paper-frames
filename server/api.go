package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const pollSeconds = 30

type Server struct {
	db  *DB
	r   *Renderer
	cfg Config
	loc *time.Location

	mu       sync.Mutex
	statuses map[string]*Status
	dirty    map[string]bool
	limits   *limiter

	mail     Mailer
	sendMail func(to, cc []string, e Email) error // the Mailer, or a fake in tests
	clock    func() time.Time                     // nil = the real clock; tests move it
}

func NewServer(db *DB, r *Renderer, cfg Config) (*Server, error) {
	loc, err := time.LoadLocation(cfg.TZ)
	if err != nil {
		return nil, err
	}
	st, err := db.LoadStatuses()
	if err != nil {
		return nil, err
	}
	db.LoadStatusExtras(st)
	srv := &Server{db: db, r: r, cfg: cfg, loc: loc, statuses: st, dirty: map[string]bool{}, limits: newLimiter(), mail: mailerFromEnv()}
	srv.sendMail = srv.mail.Send
	return srv, nil
}

func (s *Server) now() time.Time {
	if s.clock != nil {
		return s.clock().In(s.loc)
	}
	return time.Now().In(s.loc)
}

// ---------------------------------------------------------------- public router

var (
	reFrame = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	reHash  = regexp.MustCompile(`^[0-9a-f]{24}$`)
	reVer   = regexp.MustCompile(`^[0-9A-Za-z._-]{1,32}$`)
)

func (s *Server) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/frame/{id}/state", s.handleState)
	mux.HandleFunc("POST /v1/frame/{id}/report", s.handleReport)
	mux.HandleFunc("GET /v1/img/{file}", s.handleImage)
	mux.HandleFunc("GET /v1/fw/{file}", s.handleFirmware)
	mux.HandleFunc("POST /v1/enroll", s.handleEnroll)
	mux.HandleFunc("POST /v1/frame/{id}/checkin", s.handleCheckin)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if !s.limits.allow("ip:"+clientIP(r), 120, time.Minute) {
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func clientIP(r *http.Request) string {
	// the public listener is on 127.0.0.1 and only cloudflared reaches it
	if ip := r.Header.Get("CF-Connecting-IP"); ip != "" {
		return ip
	}
	return r.RemoteAddr
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// authFrame checks the token of a named frame in constant time. Failures are rate limited
// per client address.
func (s *Server) authFrame(w http.ResponseWriter, r *http.Request, id string) (*Frame, bool) {
	tok := bearer(r)
	frames, err := s.db.Frames()
	if err != nil {
		http.Error(w, "server error", 500)
		return nil, false
	}
	want := tokenHash(tok)
	var match *Frame
	for i := range frames {
		ok := subtle.ConstantTimeCompare(frames[i].TokenHash, want) == 1
		// only accepted frames get anything; pending ones wait at /v1/enroll
		if ok && frames[i].Status == "active" && (id == "" || frames[i].ID == id) && tok != "" {
			match = &frames[i]
		}
	}
	if match == nil {
		ip := clientIP(r)
		slog.Warn("auth failed", "frame", id, "ip", ip, "path", r.URL.Path)
		if !s.limits.allow("fail:"+ip, 10, time.Minute) {
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return nil, false
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="frames"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, false
	}
	if !s.limits.allow("frame:"+match.ID, 30, time.Minute) {
		http.Error(w, "slow down", http.StatusTooManyRequests)
		return nil, false
	}
	return match, true
}

func (s *Server) status(id string) *Status {
	st := s.statuses[id]
	if st == nil {
		st = &Status{Frame: id}
		s.statuses[id] = st
	}
	return st
}

func (s *Server) touch(id string) {
	s.mu.Lock()
	s.status(id).LastSeen = time.Now().Unix()
	s.dirty[id] = true
	s.mu.Unlock()
}

// Intended is what a frame should show now: the image hash, or "" when there is nothing.
func (s *Server) Intended(f *Frame) (hash string, res Resolved, err error) {
	now := s.now()
	ch, err := s.db.Channel(f.Channel)
	if err != nil {
		return "", res, err
	}
	s.mu.Lock()
	shown := s.status(f.ID).ShownHash
	s.mu.Unlock()
	if inQuiet(ch, now) && shown != "" {
		return shown, Resolved{Source: "quiet hours"}, nil
	}
	res, err = s.resolveFor(ch, f.ID, now)
	if err != nil || res.Item == 0 {
		return shown, res, err
	}
	it, err := s.db.Item(res.Item)
	if err != nil {
		return shown, res, nil
	}
	h, ok, err := s.r.Ensure(it, now)
	if err != nil {
		slog.Error("render", "item", it.ID, "err", err)
		return shown, res, nil
	}
	if !ok {
		return shown, res, nil // HTML still rendering: keep what is on the frame
	}
	return h, res, nil
}

type fwOffer struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !reFrame.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	f, ok := s.authFrame(w, r, id)
	if !ok {
		return
	}
	s.touch(id)
	hash, _, err := s.Intended(f)
	if err != nil {
		slog.Error("state", "frame", id, "err", err)
		http.Error(w, "server error", 500)
		return
	}
	var fw *fwOffer
	s.mu.Lock()
	running := s.status(id).FW
	s.mu.Unlock()
	if f.FwTarget != "" && f.FwTarget != running {
		if m, err := s.db.FirmwareByVersion(f.FwTarget); err == nil {
			fw = &fwOffer{m.Version, s.cfg.PublicURL + "/v1/fw/" + m.Version + ".bin", m.SHA256, m.Size}
		}
	}
	if hash == "" && fw == nil {
		w.WriteHeader(http.StatusNoContent) // nothing to show yet
		return
	}
	etagSrc := hash
	if fw != nil {
		etagSrc += "|fw:" + fw.Version
	}
	sum := sha256.Sum256([]byte(etagSrc))
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	if inm := r.Header.Get("If-None-Match"); inm != "" && strings.Trim(strings.TrimPrefix(inm, "W/"), " ") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	out := map[string]any{"hash": hash, "poll_s": pollSeconds}
	if hash != "" {
		sha, _, _ := s.db.RenderSHA(hash)
		out["image_url"] = s.cfg.PublicURL + "/v1/img/" + hash + ".bin"
		out["sha256"] = sha
	}
	if fw != nil {
		out["fw"] = fw
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !reFrame.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	if _, ok := s.authFrame(w, r, id); !ok {
		return
	}
	var rep Status
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&rep); err != nil {
		http.Error(w, "bad report", 400)
		return
	}
	if rep.ShownHash != "" && !reHash.MatchString(rep.ShownHash) {
		http.Error(w, "bad hash", 400)
		return
	}
	s.applyReport(id, rep, false)
	w.WriteHeader(http.StatusNoContent)
}

// applyReport stores what a frame says about itself. Battery-mode check-ins are rare and are
// written at once; always-on frames are written by the 5-minute flush.
func (s *Server) applyReport(id string, rep Status, checkin bool) Status {
	if len(rep.LastError) > 200 {
		rep.LastError = rep.LastError[:200]
	}
	if len(rep.FW) > 32 {
		rep.FW = rep.FW[:32]
	}
	if len(rep.SSID) > 32 {
		rep.SSID = rep.SSID[:32]
	}
	if len(rep.Wake) > 16 {
		rep.Wake = rep.Wake[:16]
	}
	now := s.now().Unix()
	s.mu.Lock()
	st := s.status(id)
	changed := rep.ShownHash != "" && rep.ShownHash != st.ShownHash
	st.LastSeen, st.LastReport = now, now
	if rep.ShownHash != "" {
		st.ShownHash = rep.ShownHash
	}
	st.RSSI, st.FW, st.UptimeS, st.FreeHeap, st.FreePSRAM, st.LastError = rep.RSSI, rep.FW, rep.UptimeS, rep.FreeHeap, rep.FreePSRAM, rep.LastError
	if rep.BatteryMV > 0 && rep.BatteryMV < 6000 {
		st.BatteryMV, st.BatteryPct = rep.BatteryMV, max(0, min(100, rep.BatteryPct))
	}
	if checkin {
		st.SSID, st.Channel, st.Charging, st.Power, st.Wake = rep.SSID, rep.Channel, rep.Charging, rep.Power, rep.Wake
		st.AwakeMS, st.BootCount = rep.AwakeMS, rep.BootCount
		if rep.Display == "ok" || rep.Display == "not connected" {
			st.Display = rep.Display // "unknown" (panel not used this wake) keeps the last answer
		}
	}
	snapshot := *st
	s.dirty[id] = !changed && st.Power != "battery"
	s.mu.Unlock()
	if rep.BatteryMV > 0 && !checkin {
		slog.Info("report", "frame", id, "battery_mv", rep.BatteryMV, "battery_pct", rep.BatteryPct, "rssi", rep.RSSI, "uptime_s", rep.UptimeS)
	}
	if changed {
		_, item, _ := s.db.RenderSHA(rep.ShownHash)
		s.db.AddHistory(id, rep.ShownHash, item)
		slog.Info("frame shows", "frame", id, "hash", rep.ShownHash, "item", item, "rssi", rep.RSSI, "fw", rep.FW)
	}
	if changed || snapshot.Power == "battery" {
		s.db.SaveStatus(&snapshot)
	}
	return snapshot
}

func (s *Server) handleImage(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	hash := strings.TrimSuffix(file, ".bin")
	if !strings.HasSuffix(file, ".bin") || !reHash.MatchString(hash) {
		http.NotFound(w, r)
		return
	}
	f, ok := s.authFrame(w, r, "")
	if !ok {
		return
	}
	s.touch(f.ID)
	data, err := os.ReadFile(s.r.cachePath(hash, ".bin"))
	if err != nil || len(data) != FrameBytes {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	// an explicit length: frames read exactly this many bytes (and Cloudflare keeps it)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}

func (s *Server) handleFirmware(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	ver := strings.TrimSuffix(file, ".bin")
	if !strings.HasSuffix(file, ".bin") || !reVer.MatchString(ver) {
		http.NotFound(w, r)
		return
	}
	if _, ok := s.authFrame(w, r, ""); !ok {
		return
	}
	http.ServeFile(w, r, filepath.Join(s.cfg.Data, "firmware", ver+".bin"))
}

// flushLoop writes last-seen times and reports every 5 minutes (SD card friendly).
func (s *Server) flushLoop() {
	for range time.Tick(5 * time.Minute) {
		s.flush()
	}
}

func (s *Server) flush() {
	s.mu.Lock()
	var snaps []Status
	for id, d := range s.dirty {
		if d {
			snaps = append(snaps, *s.status(id))
		}
		delete(s.dirty, id)
	}
	s.mu.Unlock()
	for i := range snaps {
		if err := s.db.SaveStatus(&snaps[i]); err != nil {
			slog.Error("flush status", "frame", snaps[i].Frame, "err", err)
		}
	}
}

// ---------------------------------------------------------------- rate limiting

type bucket struct {
	tokens float64
	last   time.Time
}

type limiter struct {
	mu sync.Mutex
	b  map[string]*bucket
}

func newLimiter() *limiter { return &limiter{b: map[string]*bucket{}} }

// allow: at most n requests per period, with a burst of n.
func (l *limiter) allow(key string, n int, per time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	b := l.b[key]
	if b == nil {
		if len(l.b) > 10000 { // forget everyone rather than grow without bound
			l.b = map[string]*bucket{}
		}
		b = &bucket{tokens: float64(n), last: now}
		l.b[key] = b
	}
	b.tokens += now.Sub(b.last).Seconds() * float64(n) / per.Seconds()
	if b.tokens > float64(n) {
		b.tokens = float64(n)
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
