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

// Pictures: what the frames show now, "Send now" for a one-off picture or message (not kept in
// the rotation), and the rotation itself in the order it will run, from today on.
func (s *Server) pagePictures(w http.ResponseWriter, r *http.Request) {
	ch, _ := s.db.Channel("main")
	now := s.now()
	minute := s.db.RotationMinute("main")
	days := s.upcoming(ch)
	type queued struct {
		Item       int64
		Name, When string
	}
	var queue []queued
	var labels []string // the day of each place in the queue, for relabelling after a drag
	for _, d := range days[min(1, len(days)):] {
		queue = append(queue, queued{d.Item, d.Name, dayLabel(now, d.Day)})
		labels = append(labels, dayLabel(now, d.Day))
	}
	p := page{"Page": "Pictures", "Queue": queue, "Labels": labels, "ChangeAt": hhmm(minute),
		"Until": changeLabel(now, minute), "Targets": s.targets(), "SendTo": "", "Instead": s.instead(ch)}
	if len(days) > 0 {
		p["Today"] = days[0]
	}
	s.render(w, r, "pictures", p)
}

// dayLabel: when a picture in the rotation starts, said the way a person would.
func dayLabel(now, at time.Time) string {
	if at.IsZero() {
		return "today"
	}
	same := func(a, b time.Time) bool { return a.Year() == b.Year() && a.YearDay() == b.YearDay() }
	switch {
	case same(at, now):
		return "later today"
	case same(at, now.AddDate(0, 0, 1)):
		return "tomorrow"
	}
	return at.Format("Mon 2 Jan")
}

// changeLabel: "tomorrow at 02:55", or "13:55 today" when the change is still to come today.
func changeLabel(now time.Time, minute int) string {
	if at := nextRotation(now, minute); at.YearDay() == now.YearDay() {
		return hhmm(minute) + " today"
	}
	return "tomorrow at " + hhmm(minute)
}

type target struct{ ID, Name string }

// targets: the frames a "show now" can go to.
func (s *Server) targets() []target {
	frames, _ := s.db.Frames()
	var out []target
	for _, f := range frames {
		if f.Status == "active" && f.Channel == "main" {
			out = append(out, target{f.ID, f.Name})
		}
	}
	return out
}

// shown: a picture on some frames instead of the rotation.
type shown struct {
	ID          int64 // the "show now" to stop; 0 = a pinned picture
	Item        int64
	Name, Where string
}

func (s *Server) instead(ch Channel) []shown {
	names := map[string]string{"": "all frames"}
	for _, t := range s.targets() {
		names[t.ID] = t.Name
	}
	var out []shown
	overrides, _ := s.db.ActiveOverrides("main", s.now().Unix())
	for _, o := range overrides {
		if where, ok := names[o.Frame]; ok {
			out = append(out, shown{o.ID, o.Item, s.itemName(o.Item), where})
		}
	}
	if res, _ := s.resolve(ch, s.now()); res.Source == "pin" {
		out = append(out, shown{0, res.Item, s.itemName(res.Item), "all frames"})
	}
	return out
}

// POST /pictures/order: ids, comma separated, the whole rotation from today on (as the page
// lists it). Today's picture stays today's; the rest run in this order. Answers JSON.
func (s *Server) postPictureOrder(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	slides, _ := s.db.Slides("main")
	byItem := map[int64]Slide{}
	for _, x := range slides {
		byItem[x.Item] = x
	}
	var order []Slide
	for _, f := range strings.Split(r.FormValue("ids"), ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(f), 10, 64)
		x, ok := byItem[id]
		if err != nil || !ok {
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"error":"the rotation changed: reload the page"}`)
			return
		}
		delete(byItem, id)
		order = append(order, x)
	}
	if len(byItem) > 0 {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"error":"the rotation changed: reload the page"}`)
		return
	}
	if err := s.saveRotation("main", order); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, `{"error":%q}`, err.Error())
		return
	}
	fmt.Fprint(w, `{"ok":true}`)
}

// POST /pictures/{id}/next: the picture moves to right after today's.
func (s *Server) postPictureNext(w http.ResponseWriter, r *http.Request) {
	id := idParam(r)
	ch, _ := s.db.Channel("main")
	days := s.upcoming(ch)
	if len(days) < 2 || days[0].Item == id {
		back(w, r, "/pictures", "", nil)
		return
	}
	slides, _ := s.db.Slides("main")
	byItem := map[int64]Slide{}
	for _, x := range slides {
		byItem[x.Item] = x
	}
	order := []Slide{byItem[days[0].Item], byItem[id]}
	for _, d := range days[1:] {
		if d.Item != id {
			order = append(order, byItem[d.Item])
		}
	}
	back(w, r, "/pictures", s.itemName(id)+" is next, from "+changeLabel(s.now(), s.db.RotationMinute("main"))+".", s.saveRotation("main", order))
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
	where, err := s.showNow(id, r.FormValue("to"))
	if err != nil {
		back(w, r, "/pictures", "", err)
		return
	}
	back(w, r, "/pictures", fmt.Sprintf("Showing %s on %s until %s. Frames on battery pick it up at their next check-in.",
		s.itemName(id), where, changeLabel(s.now(), s.db.RotationMinute("main"))), nil)
}

// showNow puts an item on one frame (to = its id) or all of them (to = "") until the next
// daily change. It answers where, for the message.
func (s *Server) showNow(id int64, to string) (string, error) {
	if _, err := s.db.Item(id); err != nil {
		return "", errors.New("no such picture")
	}
	now := s.now()
	where := "all frames"
	if to != "" {
		where = ""
		for _, t := range s.targets() {
			if t.ID == to {
				where = t.Name
			}
		}
		if where == "" {
			return "", errors.New("no such frame")
		}
		s.db.CancelFrameOverrides("main", to)
	} else {
		s.db.CancelOverrides("main")
	}
	return where, s.db.AddOverride("main", to, id, now, nextRotation(now, s.db.RotationMinute("main")))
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
