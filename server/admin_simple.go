package main

// The simple admin: Overview (frames at a glance), Pictures (the daily rotation) and More
// (links to everything else).

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type OverviewCard struct {
	ID, Name, Shown, ShownName string
	Pct                        int
	HasBattery, Charging       bool
	Bars, Signal               string
	RSSI                       int
	Status                     string   // one short line
	Problems                   []string // shown in red
}

func (s *Server) pageOverview(w http.ResponseWriter, r *http.Request) {
	frames, _ := s.db.Frames()
	ch, _ := s.db.Channel("main")
	type pv struct{ ID, Name, Hw, Ago, Status string }
	var pending []pv
	var active []Frame
	var cards []OverviewCard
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
		c := s.frameCard(f)
		o := OverviewCard{ID: c.ID, Name: c.Name, Shown: c.Shown, ShownName: c.ShownName, Pct: c.BatteryPct,
			HasBattery: c.Battery != "", Charging: c.Charging || c.Power == "USB", Bars: c.Bars, Signal: c.Signal, RSSI: c.RSSI}
		last := s.lastAwake(c.LastSeen)
		switch {
		case c.LastSeen == 0:
			o.Status = "not seen yet"
		case c.Power == "battery" && strings.HasPrefix(c.State, "asleep"):
			o.Status = "last awake " + last + " · next " + strings.TrimPrefix(c.State, "asleep, next check-in ")
		case c.Online:
			o.Status = "online · last check-in " + last
		default:
			o.Status = "last awake " + last
		}
		if c.Missed {
			o.Problems = append(o.Problems, "missed check-in")
		}
		if c.DisplayMissing {
			o.Problems = append(o.Problems, "display not connected")
		}
		if c.BatteryLow && !o.Charging {
			o.Problems = append(o.Problems, "charge me")
		}
		if strings.HasPrefix(c.State, "battery empty") {
			o.Problems = append(o.Problems, "battery empty")
		}
		cards = append(cards, o)
	}
	p := page{"Page": "Overview", "Cards": cards, "Pending": pending, "Active": active}
	now := s.now()
	if res, err := s.resolve(ch, now); err == nil {
		p["Today"] = s.itemName(res.Item)
		p["Override"] = res.Source == "override" || res.Source == "pin"
		if at, item, ok := s.nextChange(ch, now); ok {
			p["Next"] = s.itemName(item)
			p["NextAt"] = at.Format("15:04")
		}
	}
	s.render(w, r, "overview", p)
}

func (s *Server) pagePictures(w http.ResponseWriter, r *http.Request) {
	ch, _ := s.db.Channel("main")
	days := s.upcoming(ch)
	type pc struct {
		RotationDay
		When        string
		First, Last bool
	}
	var list []pc
	for i, d := range days {
		when := "today"
		switch {
		case d.Today:
		case i == 1:
			when = "tomorrow"
		default:
			when = d.Day.Format("Mon 2 Jan")
		}
		list = append(list, pc{d, when, false, false})
	}
	// position in the stored order, for the up/down buttons
	slides, _ := s.db.Slides("main")
	pos := map[int64]int{}
	for i, x := range slides {
		pos[x.Item] = i
	}
	for i := range list {
		list[i].First = pos[list[i].Item] == 0
		list[i].Last = pos[list[i].Item] == len(slides)-1
	}
	// what is shown instead of the rotation, and on which frames
	frames, _ := s.db.Frames()
	type fr struct{ ID, Name string }
	var targets []fr
	names := map[string]string{"": "all frames"}
	for _, f := range frames {
		if f.Status == "active" && f.Channel == "main" {
			targets = append(targets, fr{f.ID, f.Name})
			names[f.ID] = f.Name
		}
	}
	type shown struct {
		ID          int64 // the "show now" to stop; 0 = a pinned picture
		Name, Where string
	}
	var instead []shown
	overrides, _ := s.db.ActiveOverrides("main", s.now().Unix())
	for _, o := range overrides {
		if where, ok := names[o.Frame]; ok {
			instead = append(instead, shown{o.ID, s.itemName(o.Item), where})
		}
	}
	if res, _ := s.resolve(ch, s.now()); res.Source == "pin" {
		instead = append(instead, shown{0, s.itemName(res.Item), "all frames"})
	}
	today := ""
	if len(list) > 0 {
		today = list[0].Name
	}
	s.render(w, r, "pictures", page{"Page": "Pictures", "List": list, "ChangeAt": hhmm(s.db.RotationMinute("main")),
		"Instead": instead, "Targets": targets, "TodayName": today})
}

func (s *Server) postPictureMove(w http.ResponseWriter, r *http.Request) {
	id := idParam(r)
	slides, _ := s.db.Slides("main")
	for i, x := range slides {
		if x.Item != id {
			continue
		}
		j := i - 1
		if r.FormValue("dir") == "down" {
			j = i + 1
		}
		if j >= 0 && j < len(slides) {
			slides[i], slides[j] = slides[j], slides[i]
			back(w, r, "/pictures", "", s.saveRotation("main", slides))
			return
		}
	}
	back(w, r, "/pictures", "", nil)
}

func (s *Server) postPictureRemove(w http.ResponseWriter, r *http.Request) {
	id := idParam(r)
	slides, _ := s.db.Slides("main")
	var keep []Slide
	for _, x := range slides {
		if x.Item != id {
			keep = append(keep, x)
		}
	}
	back(w, r, "/pictures", "Removed from the rotation. It stays in the library (More).", s.saveRotation("main", keep))
}

// Show now, on all frames or one: until the next daily change, then the rotation carries on.
// Showing on all frames replaces every earlier "show now"; on one frame, only that frame's.
func (s *Server) postPictureShow(w http.ResponseWriter, r *http.Request) {
	id := idParam(r)
	if _, err := s.db.Item(id); err != nil {
		back(w, r, "/pictures", "", errors.New("no such picture"))
		return
	}
	now := s.now()
	minute := s.db.RotationMinute("main")
	to, where := r.FormValue("to"), "all frames"
	if to != "" {
		where = ""
		frames, _ := s.db.Frames()
		for _, f := range frames {
			if f.ID == to && f.Status == "active" && f.Channel == "main" {
				where = f.Name
			}
		}
		if where == "" {
			back(w, r, "/pictures", "", errors.New("no such frame"))
			return
		}
		s.db.CancelFrameOverrides("main", to)
	} else {
		s.db.CancelOverrides("main")
	}
	err := s.db.AddOverride("main", to, id, now, nextRotation(now, minute))
	back(w, r, "/pictures", fmt.Sprintf("Showing %s on %s until %s. Frames on battery pick it up at their next check-in.", s.itemName(id), where, hhmm(minute)), err)
}

// POST /pictures/time: the daily change time, "hh:mm".
func (s *Server) postPictureTime(w http.ResponseWriter, r *http.Request) {
	t, err := time.Parse("15:04", strings.TrimSpace(r.FormValue("at")))
	if err != nil {
		back(w, r, "/pictures", "", errors.New("time: use hh:mm, for example 07:30"))
		return
	}
	m := t.Hour()*60 + t.Minute()
	err = s.setRotationTime("main", m)
	back(w, r, "/pictures", fmt.Sprintf("The picture now changes every day at %s. Today's stays until then.", hhmm(m)), err)
}

// POST /pictures/stop: end one "show now" (id 0: unpin); those frames go back to today's picture.
func (s *Server) postPictureStop(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	var err error
	if id == 0 {
		err = s.db.SetSlideshowMode("main")
	} else {
		err = s.db.CancelOverride("main", id)
	}
	today := ""
	if days := s.upcoming(mustChannel(s, "main")); len(days) > 0 {
		today = " (" + days[0].Name + ")"
	}
	back(w, r, "/pictures", "Stopped. Those frames go back to today's picture"+today+" at their next check-in.", err)
}

func mustChannel(s *Server, id string) Channel { ch, _ := s.db.Channel(id); return ch }

func (s *Server) postBackToRotation(w http.ResponseWriter, r *http.Request) {
	s.db.CancelOverrides("main")
	err := s.db.SetSlideshowMode("main")
	back(w, r, "/pictures", "Back to the daily rotation.", err)
}

func (s *Server) pageMore(w http.ResponseWriter, r *http.Request) {
	frames, _ := s.db.Frames()
	s.render(w, r, "more", page{"Page": "More", "Frames": frames})
}

// lastAwake: "21:45 (2 min ago)", or "Sat 21:45" when it was not today.
func (s *Server) lastAwake(unix int64) string {
	t, now := time.Unix(unix, 0).In(s.loc), s.now().In(s.loc)
	if t.Year() != now.Year() || t.YearDay() != now.YearDay() {
		return t.Format("Mon 15:04")
	}
	return t.Format("15:04") + " (" + ago(unix) + ")"
}
