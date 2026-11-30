package main

import "time"

// What a channel shows right now, in order of precedence:
//  1. an override (a message with an expiry), newest first
//  2. a schedule rule whose weekday and time window match
//  3. a pinned item ("show until changed")
//  4. the slideshow, positioned from the clock so every frame on the channel agrees
type Resolved struct {
	Item   int64
	Source string    // override, schedule, pin, slideshow, none
	Until  time.Time // when this choice ends by itself (zero = open-ended)
}

// resolve: what the channel as a whole shows (overrides aimed at one frame left out).
func (s *Server) resolve(ch Channel, now time.Time) (Resolved, error) {
	return s.resolveFor(ch, "", now)
}

// resolveFor: what one frame shows, counting overrides aimed at it.
func (s *Server) resolveFor(ch Channel, frame string, now time.Time) (Resolved, error) {
	db := s.db
	if o, err := db.ActiveOverride(ch.ID, frame, now.Unix()); err != nil {
		return Resolved{}, err
	} else if o != nil {
		return Resolved{Item: o.Item, Source: "override", Until: time.Unix(o.Expires, 0)}, nil
	}
	scheds, err := db.Schedules(ch.ID)
	if err != nil {
		return Resolved{}, err
	}
	for _, s := range scheds {
		if until, ok := scheduleMatch(s, now); ok {
			return Resolved{Item: s.Item, Source: "schedule", Until: until}, nil
		}
	}
	if ch.Mode == "pin" && ch.PinItem > 0 {
		return Resolved{Item: ch.PinItem, Source: "pin"}, nil
	}
	if item, until, ok := s.rotationAt(ch, now); ok {
		return Resolved{Item: item, Source: "slideshow", Until: until}, nil
	}
	return Resolved{Source: "none"}, nil
}

// scheduleMatch: Days bit 0 = Monday. A window may cross midnight (start > end); it then
// belongs to the day it starts on.
func scheduleMatch(s Schedule, now time.Time) (time.Time, bool) {
	min := now.Hour()*60 + now.Minute()
	wd := (int(now.Weekday()) + 6) % 7 // Monday = 0
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if s.StartMin <= s.EndMin {
		if s.Days&(1<<wd) != 0 && min >= s.StartMin && min < s.EndMin {
			return midnight.Add(time.Duration(s.EndMin) * time.Minute), true
		}
		return time.Time{}, false
	}
	if s.Days&(1<<wd) != 0 && min >= s.StartMin {
		return midnight.Add(24*time.Hour + time.Duration(s.EndMin)*time.Minute), true
	}
	prev := (wd + 6) % 7
	if s.Days&(1<<prev) != 0 && min < s.EndMin {
		return midnight.Add(time.Duration(s.EndMin) * time.Minute), true
	}
	return time.Time{}, false
}

// inQuiet: no redraws between QuietStart and QuietEnd (minutes after midnight, may wrap).
func inQuiet(ch Channel, now time.Time) bool {
	if ch.QuietStart < 0 || ch.QuietStart == ch.QuietEnd {
		return false
	}
	m := now.Hour()*60 + now.Minute()
	if ch.QuietStart < ch.QuietEnd {
		return m >= ch.QuietStart && m < ch.QuietEnd
	}
	return m >= ch.QuietStart || m < ch.QuietEnd
}

// nextChange: when the channel's picture changes by itself (slideshow step, end of an
// override or schedule window) and what comes next. ok is false for a pinned item.
func (s *Server) nextChange(ch Channel, now time.Time) (at time.Time, item int64, ok bool) {
	res, err := s.resolve(ch, now)
	if err != nil || res.Until.IsZero() {
		return time.Time{}, 0, false
	}
	next, err := s.resolve(ch, res.Until.Add(time.Second))
	if err != nil {
		return time.Time{}, 0, false
	}
	return res.Until, next.Item, true
}
