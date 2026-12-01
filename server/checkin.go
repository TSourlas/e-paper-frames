package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// POST /v1/frame/{id}/checkin: one call per wake (firmware 0.6+). The frame sends what it shows
// and its telemetry; the server answers with what to show, the next wake time, its own clock,
// a firmware offer, and the frame's name and owner email (for the setup page's prefill).

type checkinReq struct {
	Status
	Portal *struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	} `json:"portal,omitempty"` // only after someone used the setup page
}

type checkinResp struct {
	Hash        string   `json:"hash"`
	ImageURL    string   `json:"image_url,omitempty"`
	SHA256      string   `json:"sha256,omitempty"`
	PollS       int      `json:"poll_s"`
	NextCheckAt int64    `json:"next_check_at"` // UTC epoch seconds
	ServerTime  int64    `json:"server_time"`
	Name        string   `json:"name"`
	Email       string   `json:"email"`
	FW          *fwOffer `json:"fw,omitempty"`
	Etag        string   `json:"etag"`
}

const historyEvery = 5 * time.Minute // always-on frames (on a charger): one history row per 5 minutes

func (s *Server) handleCheckin(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !reFrame.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	f, ok := s.authFrame(w, r, id)
	if !ok {
		return
	}
	var req checkinReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "bad check-in", 400)
		return
	}
	if req.ShownHash != "" && !reHash.MatchString(req.ShownHash) {
		http.Error(w, "bad hash", 400)
		return
	}
	if req.Power != "usb" && req.Power != "battery" {
		req.Power = ""
	}
	now := s.now()

	// names and emails typed on the setup page
	if p := req.Portal; p != nil {
		name := cleanName(p.Name)
		email := strings.TrimSpace(p.Email)
		if email != "" && !validEmail(email) {
			email = ""
		}
		if err := s.db.SetNameEmail(id, name, email); err == nil {
			slog.Info("setup page values", "frame", id, "name", name, "email", email)
			if name != "" {
				f.Name = name
			}
		}
	}

	st := s.applyReport(id, req.Status, true)
	s.checkWelcome(f)

	// history: every battery check-in, and every 15 minutes for always-on frames
	if st.Power == "battery" || now.Unix()-s.db.LastSampleAt(id) >= int64(historyEvery.Seconds()) {
		s.db.AddSample(id, Sample{At: now.Unix(), Power: st.Power, MV: st.BatteryMV, Pct: st.BatteryPct, Charging: st.Charging,
			RSSI: st.RSSI, SSID: st.SSID, Channel: st.Channel, FW: st.FW, Wake: st.Wake, AwakeMS: st.AwakeMS,
			BootCount: st.BootCount, LastError: st.LastError})
	}
	s.checkLowBattery(f, st)

	email, sched := s.db.FrameMeta(id)
	next := parseWakeSchedule(sched).Next(now)
	s.mu.Lock()
	s.status(id).NextCheckAt = next.Unix()
	s.mu.Unlock()
	if st.Power == "battery" {
		s.db.SaveStatusExtras(&Status{Frame: id, SSID: st.SSID, Channel: st.Channel, Charging: st.Charging, Power: st.Power,
			Wake: st.Wake, AwakeMS: st.AwakeMS, BootCount: st.BootCount, NextCheckAt: next.Unix(), Display: st.Display})
	}

	hash, _, err := s.Intended(f)
	if err != nil {
		http.Error(w, "server error", 500)
		return
	}
	resp := checkinResp{Hash: hash, PollS: pollSeconds, NextCheckAt: next.Unix(), ServerTime: time.Now().Unix(),
		Name: f.Name, Email: email}
	if hash != "" {
		sha, _, _ := s.db.RenderSHA(hash)
		resp.ImageURL, resp.SHA256 = s.cfg.PublicURL+"/v1/img/"+hash+".bin", sha
	}
	if f.FwTarget != "" && f.FwTarget != st.FW {
		if m, err := s.db.FirmwareByVersion(f.FwTarget); err == nil {
			resp.FW = &fwOffer{m.Version, s.cfg.PublicURL + "/v1/fw/" + m.Version + ".bin", m.SHA256, m.Size}
		}
	}
	sum := sha256.Sum256([]byte(hash + "|" + f.FwTarget))
	resp.Etag = hex.EncodeToString(sum[:8])
	if st.Power == "battery" {
		slog.Info("check-in", "frame", id, "battery_pct", st.BatteryPct, "battery_mv", st.BatteryMV, "charging", st.Charging,
			"rssi", st.RSSI, "wake", st.Wake, "awake_ms", st.AwakeMS, "next", next.Format("15:04"))
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}
