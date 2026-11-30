package main

import (
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Frames join by themselves: after Wi-Fi setup a new frame makes its own token and calls
// /v1/enroll with its MAC and the name typed on the setup page. It shows up on the admin
// dashboard as waiting; nothing is served to it until someone accepts it there.

var (
	reHw    = regexp.MustCompile(`^[0-9a-f]{12}$`)
	reToken = regexp.MustCompile(`^[A-Za-z0-9_-]{32,64}$`)
)

const maxPending = 10

func cleanName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if r := []rune(s); len(r) > 40 {
		s = string(r[:40])
	}
	return s
}

var greek = map[rune]string{
	'α': "a", 'β': "v", 'γ': "g", 'δ': "d", 'ε': "e", 'ζ': "z", 'η': "i", 'θ': "th", 'ι': "i", 'κ': "k",
	'λ': "l", 'μ': "m", 'ν': "n", 'ξ': "x", 'ο': "o", 'π': "p", 'ρ': "r", 'σ': "s", 'ς': "s", 'τ': "t",
	'υ': "y", 'φ': "f", 'χ': "ch", 'ψ': "ps", 'ω': "o", 'ά': "a", 'έ': "e", 'ή': "i", 'ί': "i", 'ό': "o",
	'ύ': "y", 'ώ': "o", 'ϊ': "i", 'ϋ': "y", 'ΐ': "i", 'ΰ': "y",
}

// slug makes a frame id from its name: "Γονείς" -> "goneis", "Mum & Dad" -> "mum-dad".
func slug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		if t, ok := greek[r]; ok {
			b.WriteString(t)
			dash = false
		} else if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 24 {
		out = strings.Trim(out[:24], "-")
	}
	return out
}

func (s *Server) handleEnroll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HwID  string `json:"hw_id"`
		Name  string `json:"name"`
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	req.HwID = strings.ToLower(req.HwID)
	if !reHw.MatchString(req.HwID) || !reToken.MatchString(req.Token) {
		http.Error(w, "bad request", 400)
		return
	}
	name := cleanName(req.Name)
	if name == "" {
		name = "Frame " + strings.ToUpper(req.HwID[8:])
	}
	ip := clientIP(r)
	reply := func(code int, id, status string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]string{"id": id, "status": status})
	}
	f, err := s.db.FrameByHw(req.HwID)
	if err != nil {
		http.Error(w, "server error", 500)
		return
	}
	// a known frame asking again with its own token: cheap, allowed often
	if f != nil && subtle.ConstantTimeCompare(f.TokenHash, tokenHash(req.Token)) == 1 {
		if !s.limits.allow("enroll-known:"+req.HwID, 4, time.Minute) {
			http.Error(w, "slow down", http.StatusTooManyRequests)
			return
		}
		switch f.Status {
		case "active":
			reply(200, f.ID, "active")
		case "rejected":
			reply(403, f.ID, "rejected")
		default:
			s.db.TouchRequest(f.ID, cleanName(req.Name))
			reply(202, f.ID, "pending")
		}
		return
	}
	// anything that creates or changes a record: a few per hour per address
	if !s.limits.allow("enroll-new:"+ip, 6, time.Hour) {
		http.Error(w, "slow down", http.StatusTooManyRequests)
		return
	}
	if f != nil {
		if f.Status == "rejected" {
			reply(403, f.ID, "rejected")
			return
		}
		// same hardware, new token: its settings were wiped. Accept it again to let it back in.
		if err := s.db.ReRegister(f.ID, req.Token); err != nil {
			http.Error(w, "server error", 500)
			return
		}
		slog.Warn("frame re-registered with a new token: needs accepting again", "frame", f.ID, "hw", req.HwID, "ip", ip)
		reply(202, f.ID, "pending")
		return
	}
	if s.db.CountPending() >= maxPending {
		http.Error(w, "too many frames waiting", http.StatusTooManyRequests)
		return
	}
	id := slug(name)
	if id == "" || !reFrame.MatchString(id) {
		id = "frame-" + req.HwID[8:]
	}
	base := id
	for n := 2; s.db.FrameIDTaken(id); n++ {
		id = base + "-" + strconv.Itoa(n)
	}
	if err := s.db.AddPendingFrame(id, name, req.HwID, req.Token); err != nil {
		http.Error(w, "server error", 500)
		return
	}
	slog.Info("new frame waiting for approval", "frame", id, "name", name, "hw", req.HwID, "ip", ip)
	reply(202, id, "pending")
}
