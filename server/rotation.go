package main

// Daily rotation: one picture per day, changing at a time set on the Pictures page (02:55 by
// default, so frames on battery pick it up at their 03:00 wake).
//
// The channel remembers which picture is current (rot_item) and since which rotation day
// (rot_day); every daily change moves one step along the list. Editing the list re-anchors on the
// current picture, so adding or reordering pictures never changes today's.

import "time"

const defaultRotationMinute = 2*60 + 55 // 02:55

// rotationDay counts days since 2000-01-01, each starting at the change time (minutes after
// midnight, local). Calendar dates, not 24-hour steps, so DST changes do not shift it.
func rotationDay(t time.Time, minute int) int64 {
	y, m, d := t.Date()
	if t.Hour()*60+t.Minute() < minute {
		y, m, d = t.AddDate(0, 0, -1).Date()
	}
	day := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return int64(day.Sub(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)).Hours() / 24)
}

// nextRotation: the next change after t.
func nextRotation(t time.Time, minute int) time.Time {
	at := time.Date(t.Year(), t.Month(), t.Day(), 0, minute, 0, 0, t.Location())
	if !at.After(t) {
		at = time.Date(t.Year(), t.Month(), t.Day()+1, 0, minute, 0, 0, t.Location())
	}
	return at
}

// rotationIndex: position in slides of the picture shown at time t.
func rotationIndex(slides []Slide, rotItem, rotDay int64, t time.Time, minute int) int {
	n := len(slides)
	if n == 0 {
		return -1
	}
	idx := 0
	for i, s := range slides {
		if s.Item == rotItem {
			idx = i
			break
		}
	}
	steps := rotationDay(t, minute) - rotDay
	if rotItem == 0 {
		steps = 0
	}
	return int(((int64(idx)+steps)%int64(n) + int64(n)) % int64(n))
}

// rotationAt: the picture for time t and when it changes.
func (s *Server) rotationAt(ch Channel, t time.Time) (int64, time.Time, bool) {
	slides, err := s.db.Slides(ch.ID)
	if err != nil || len(slides) == 0 {
		return 0, time.Time{}, false
	}
	item, day := s.db.Rotation(ch.ID)
	minute := s.db.RotationMinute(ch.ID)
	if item == 0 { // first use: start at the top of the list today
		item, day = slides[0].Item, rotationDay(t, minute)
		s.db.SetRotation(ch.ID, item, day)
	}
	i := rotationIndex(slides, item, day, t, minute)
	return slides[i].Item, nextRotation(t, minute), true
}

// saveRotation replaces the list and keeps today's picture: if it is still in the list it
// stays current; if it was removed, the picture now at its position takes over.
func (s *Server) saveRotation(channel string, slides []Slide) error {
	now := s.now()
	old, _ := s.db.Slides(channel)
	item, day := s.db.Rotation(channel)
	minute := s.db.RotationMinute(channel)
	pos := rotationIndex(old, item, day, now, minute)
	current := int64(0)
	if pos >= 0 {
		current = old[pos].Item
	}
	if err := s.db.SetSlides(channel, slides); err != nil {
		return err
	}
	if len(slides) == 0 {
		return s.db.SetRotation(channel, 0, 0)
	}
	keep := slides[0].Item
	found := false
	for _, x := range slides {
		if x.Item == current {
			keep, found = current, true
		}
	}
	if !found && pos >= 0 {
		keep = slides[min(pos, len(slides)-1)].Item
	}
	return s.db.SetRotation(channel, keep, rotationDay(now, minute))
}

// Upcoming lists the rotation from today on: which picture shows on which day.
type RotationDay struct {
	Item  int64
	Name  string
	Day   time.Time // when it starts (zero for today)
	Today bool
}

func (s *Server) upcoming(ch Channel) []RotationDay {
	slides, _ := s.db.Slides(ch.ID)
	if len(slides) == 0 {
		return nil
	}
	now := s.now()
	item, day := s.db.Rotation(ch.ID)
	minute := s.db.RotationMinute(ch.ID)
	start := rotationIndex(slides, item, day, now, minute)
	out := make([]RotationDay, 0, len(slides))
	at := nextRotation(now, minute)
	for k := 0; k < len(slides); k++ {
		x := slides[(start+k)%len(slides)]
		rd := RotationDay{Item: x.Item, Name: s.itemName(x.Item), Today: k == 0}
		if k > 0 {
			rd.Day = at
			at = time.Date(at.Year(), at.Month(), at.Day()+1, 0, minute, 0, 0, at.Location())
		}
		out = append(out, rd)
	}
	return out
}

// setRotationTime moves the daily change to hh:mm. Today's picture stays until the next change
// at the new time, and a "show now" picture lasts until then too.
func (s *Server) setRotationTime(channel string, minute int) error {
	now := s.now()
	old := s.db.RotationMinute(channel)
	slides, _ := s.db.Slides(channel)
	item, day := s.db.Rotation(channel)
	if i := rotationIndex(slides, item, day, now, old); i >= 0 {
		item = slides[i].Item
	}
	if err := s.db.SetRotationTime(channel, minute, item, rotationDay(now, minute)); err != nil {
		return err
	}
	active, _ := s.db.ActiveOverrides(channel, now.Unix())
	if len(active) == 0 {
		return nil
	}
	s.db.CancelOverrides(channel)
	for i := len(active) - 1; i >= 0; i-- { // oldest first, so the newest stays newest
		if err := s.db.AddOverride(channel, active[i].Frame, active[i].Item, now, nextRotation(now, minute)); err != nil {
			return err
		}
	}
	return nil
}
