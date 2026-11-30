package main

// Admin: the per-frame cards (battery, Wi-Fi, check-ins), each frame's settings (name, owner
// email, wake schedule) and the Notifications page.

import (
	"errors"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type FrameCard struct {
	ID, Name, Email                           string
	Shown, ShownName, IntendedName, LastError string
	FW, Uptime, SeenAgo                       string
	LastSeen                                  int64 // unix seconds of the last check-in, 0 = never
	Online, InSync, Missed                    bool
	Power                                     string // "USB", "battery" or ""
	State                                     string // e.g. "online", "asleep, next check-in 14:00"
	Battery                                   string // "3.92 V · 66 %"
	BatteryPct                                int
	BatteryLow, Charging                      bool
	DaysLeft                                  string
	Graph                                     template.HTML
	RSSI, Channel                             int
	SSID, Bars, Signal                        string
	Wake                                      string
	AwakeMS, BootCount                        int64
	Schedule                                  string
	DisplayMissing                            bool
}

func signal(rssi int) (bars, label string) {
	switch {
	case rssi == 0:
		return "", ""
	case rssi > -60:
		return "▂▄▆█", "excellent"
	case rssi > -70:
		return "▂▄▆", "good"
	case rssi > -80:
		return "▂▄", "weak"
	}
	return "▂", "poor"
}

func (s *Server) frameCard(f *Frame) FrameCard {
	s.mu.Lock()
	st := *s.status(f.ID)
	s.mu.Unlock()
	now := s.now()
	email, sched := s.db.FrameMeta(f.ID)
	ws := parseWakeSchedule(sched)
	intended, ires, _ := s.Intended(f)
	c := FrameCard{ID: f.ID, Name: f.Name, Email: email, Shown: st.ShownHash, SeenAgo: ago(st.LastSeen), LastSeen: st.LastSeen, FW: st.FW,
		LastError: st.LastError, InSync: intended == "" || intended == st.ShownHash, IntendedName: s.itemName(ires.Item),
		RSSI: st.RSSI, SSID: st.SSID, Channel: st.Channel, Wake: st.Wake, AwakeMS: st.AwakeMS, BootCount: st.BootCount,
		Charging: st.Charging, Schedule: ws.Describe(), DisplayMissing: st.Display == "not connected"}
	c.Bars, c.Signal = signal(st.RSSI)
	if _, item, ok := s.db.RenderSHA(st.ShownHash); ok {
		c.ShownName = s.itemName(item)
	}
	if st.UptimeS > 0 {
		c.Uptime = (time.Duration(st.UptimeS) * time.Second).Truncate(time.Minute).String()
	}
	seen := time.Unix(st.LastSeen, 0)
	power := st.Power
	// A frame on USB checks in every 30 s. Gone quiet with a battery fitted, it was almost
	// certainly unplugged: it sleeps on battery until its next check-in without saying so, so
	// show it asleep rather than "charging" until it reports again.
	if power == "usb" && st.BatteryMV > 0 && st.NextCheckAt > 0 && now.Sub(seen) >= 2*pollSeconds*time.Second {
		power, c.Charging = "battery", false
	}
	switch power {
	case "battery":
		c.Power = "battery"
		next := time.Unix(st.NextCheckAt, 0).In(s.loc)
		c.Missed = st.NextCheckAt > 0 && now.After(next.Add(15*time.Minute))
		c.Online = st.LastSeen > 0 && !c.Missed
		if batteryEmpty(st) {
			c.Missed, c.Online = false, false
			c.State = "battery empty: shows “charge me”, checks for a charger every hour"
		} else if c.Missed {
			c.State = fmt.Sprintf("missed check-in (expected %s)", next.Format("Mon 15:04"))
		} else {
			c.State = "asleep, next check-in " + next.Format("15:04")
		}
	default:
		if st.Power == "usb" {
			c.Power = "USB"
		}
		c.Online = st.LastSeen > 0 && now.Sub(seen) < 2*pollSeconds*time.Second
		c.Missed = st.LastSeen > 0 && !c.Online && ws.Missed(seen.In(s.loc), now, 15*time.Minute) > 0
		if c.Online {
			c.State = "online"
		} else {
			c.State = "offline"
		}
	}
	if st.BatteryMV > 0 {
		c.BatteryPct = st.BatteryPct
		c.Battery = fmt.Sprintf("%.2f V · %d%%", float64(st.BatteryMV)/1000, st.BatteryPct)
		c.BatteryLow = st.BatteryPct < 20
		if d, ok := s.daysLeft(f.ID); ok {
			c.DaysLeft = fmt.Sprintf("about %d days left", int(math.Max(1, math.Round(d))))
		} else if st.Power == "battery" {
			c.DaysLeft = "days left: estimated after 2 days on battery"
		}
	}
	samples, _ := s.db.Samples(f.ID, now.Add(-30*24*time.Hour).Unix())
	c.Graph = batteryGraph(samples, now)
	return c
}

// batteryGraph: 30 days of battery %, as a small inline SVG (no scripts, no libraries).
// Charging readings are drawn as dots on top of the line.
func batteryGraph(samples []Sample, now time.Time) template.HTML {
	const w, h = 300.0, 48.0
	start := now.Add(-30 * 24 * time.Hour).Unix()
	span := float64(now.Unix() - start)
	var line, dots strings.Builder
	n := 0
	for _, x := range samples {
		if x.MV == 0 {
			continue
		}
		px := float64(x.At-start) / span * w
		py := h - float64(x.Pct)/100*h
		fmt.Fprintf(&line, "%.1f,%.1f ", px, py)
		if x.Charging || x.Power == "usb" {
			fmt.Fprintf(&dots, `<circle cx="%.1f" cy="%.1f" r="1.6"/>`, px, py)
		}
		n++
	}
	if n < 2 {
		return ""
	}
	svg := fmt.Sprintf(`<svg class="graph" viewBox="0 0 %.0f %.0f" preserveAspectRatio="none" role="img" aria-label="battery, last 30 days">`+
		`<line x1="0" y1="%.1f" x2="%.0f" y2="%.1f" class="g20"/><polyline points="%s"/><g>%s</g></svg>`,
		w, h, h*0.8, w, h*0.8, line.String(), dots.String())
	return template.HTML(svg)
}

// ---------------------------------------------------------------- frame settings

func (s *Server) pageFrameSettings(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	frames, _ := s.db.Frames()
	var f *Frame
	for i := range frames {
		if frames[i].ID == id {
			f = &frames[i]
		}
	}
	if f == nil {
		http.NotFound(w, r)
		return
	}
	email, sched := s.db.FrameMeta(id)
	ws := parseWakeSchedule(sched)
	day, night := ws.Windows[0], Window{Every: 180}
	if len(ws.Windows) > 1 {
		night = ws.Windows[1]
	}
	s.render(w, r, "framesettings", page{"Page": "Frames", "F": f, "Email": email, "DayFrom": hhmm(day.From), "DayTo": hhmm(day.To),
		"DayEvery": day.Every, "NightEvery": night.Every, "Schedule": ws.Describe(), "Card": s.frameCard(f)})
}

func (s *Server) postFrameSettings(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	to := "/frames/" + id + "/settings"
	name := cleanName(r.FormValue("name"))
	email := strings.TrimSpace(r.FormValue("email"))
	if name == "" {
		back(w, r, to, "", errors.New("give the frame a name"))
		return
	}
	if email != "" && !validEmail(email) {
		back(w, r, to, "", fmt.Errorf("%q is not an email address", email))
		return
	}
	from, err1 := parseHHMM(r.FormValue("day_from"))
	until, err2 := parseHHMM(r.FormValue("day_to"))
	de, _ := strconv.Atoi(r.FormValue("day_every"))
	ne, _ := strconv.Atoi(r.FormValue("night_every"))
	if err := errors.Join(err1, err2); err != nil {
		back(w, r, to, "", err)
		return
	}
	if de < 15 || ne < 15 || de > 720 || ne > 720 || from == until || until == 1440 && from == 0 {
		back(w, r, to, "", errors.New("intervals are 15 to 720 minutes, and day and night need different start times"))
		return
	}
	ws := WakeSchedule{Windows: []Window{{From: from, To: until % 1440, Every: de}, {From: until % 1440, To: from, Every: ne}}}
	err := s.db.SetFrameMeta(id, name, email, ws.String())
	back(w, r, to, "Saved. The frame gets the new schedule at its next check-in.", err)
}

// ---------------------------------------------------------------- notifications

func (s *Server) pageNotifications(w http.ResponseWriter, r *http.Request) {
	ns, _ := s.db.Notifications(200)
	type nv struct {
		Notification
		When string
	}
	var out []nv
	for _, n := range ns {
		out = append(out, nv{n, time.Unix(n.At, 0).In(s.loc).Format("Mon 02 Jan 15:04")})
	}
	frames, _ := s.db.Frames()
	var active []Frame
	for _, f := range frames {
		if f.Status == "active" {
			active = append(active, f)
		}
	}
	s.render(w, r, "notifications", page{"Page": "Notifications", "Rows": out, "Enabled": s.mail.Enabled(), "Frames": active,
		"SMTPHost": s.mail.Host, "From": s.mail.From, "Admin": s.mail.Admin})
}

func (s *Server) postTestEmail(w http.ResponseWriter, r *http.Request) {
	to := strings.TrimSpace(r.FormValue("to"))
	if !validEmail(to) {
		back(w, r, "/notifications", "", fmt.Errorf("%q is not an email address", to))
		return
	}
	// a sample of one of the real emails, about the chosen frame; it changes no alert state
	if kind := r.FormValue("kind"); kind == "welcome" || kind == "low-battery" || kind == "offline" || kind == "charged" {
		frames, _ := s.db.Frames()
		var f *Frame
		for i := range frames {
			if frames[i].Status == "active" && (f == nil || frames[i].ID == r.FormValue("frame")) {
				f = &frames[i]
			}
		}
		if f == nil {
			back(w, r, "/notifications", "", errors.New("no frame to make a sample with"))
			return
		}
		s.mu.Lock()
		st := *s.status(f.ID)
		s.mu.Unlock()
		var subject, body string
		switch kind {
		case "welcome":
			subject, body = s.welcomeText(f)
		case "low-battery":
			subject, body = s.lowBatteryText(f, min(st.BatteryPct, 18))
		case "charged":
			subject, body = s.chargedText(f)
		case "offline":
			if st.LastSeen == 0 {
				st.LastSeen = s.now().Add(-25 * time.Hour).Unix()
			}
			subject, body = s.offlineText(f, st)
		}
		s.notify(kind, f.ID, []string{to}, nil, "[sample] "+subject, body)
		back(w, r, "/notifications", "Sample sent to "+to+".", nil)
		return
	}
	s.notify("test", "", []string{to}, nil, "Δοκιμή από τις κορνίζες / test from the frames",
		"Αν διαβάζεις αυτό, τα email των κορνιζών δουλεύουν.\nIf you can read this, the frames can send email.\n")
	msg := "Test email sent to " + to + "."
	if !s.mail.Enabled() {
		msg = "SMTP is not set up, so the test email was only logged (below)."
	}
	back(w, r, "/notifications", msg, nil)
}
