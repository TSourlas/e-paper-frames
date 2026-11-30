package main

import (
	"path/filepath"
	"testing"
	"time"
)

func TestDailyRotation(t *testing.T) {
	dir := t.TempDir()
	db, err := OpenDB(filepath.Join(dir, "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b", "c"} {
		db.AddItem(&Item{Kind: "text", Name: n, Params: []byte(`{}`)})
	}
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 1, 10, 0, 0, 0, loc)}
	s, _ := NewServer(db, NewRenderer(db, dir, ""), Config{TZ: "Europe/Athens", Data: dir})
	s.clock = clock.now
	s.saveRotation("main", []Slide{{Item: 1}, {Item: 2}})
	ch, _ := db.Channel("main")
	show := func() int64 { r, _ := s.resolve(ch, s.now()); return r.Item }
	if show() != 1 {
		t.Fatalf("day 0: %d", show())
	}
	at, item, ok := s.nextChange(ch, s.now())
	if !ok || item != 2 || at.Format("Jan 2 15:04") != "Dec 2 02:55" {
		t.Fatalf("next change: %v %d %s", ok, item, at.Format("Jan 2 15:04"))
	}
	clock.t = time.Date(2026, 12, 2, 2, 54, 0, 0, loc)
	if show() != 1 {
		t.Fatal("02:54 is still yesterday's picture")
	}
	clock.t = time.Date(2026, 12, 2, 2, 55, 0, 0, loc)
	if show() != 2 {
		t.Fatal("02:55: the next picture")
	}
	// adding a picture keeps today's
	s.saveRotation("main", []Slide{{Item: 1}, {Item: 3}, {Item: 2}})
	if show() != 2 {
		t.Fatalf("after adding: %d, want today's 2 kept", show())
	}
	clock.t = time.Date(2026, 12, 3, 9, 0, 0, 0, loc)
	if show() != 1 { // list is 1,3,2: after 2 comes 1
		t.Fatalf("next day: %d", show())
	}
	// DST: 27-28 Mar 2027 the clock jumps; one step per calendar day still
	clock.t = time.Date(2027, 3, 27, 12, 0, 0, 0, loc)
	d0 := show()
	clock.t = time.Date(2027, 3, 28, 12, 0, 0, 0, loc)
	if d1 := show(); d1 == d0 {
		t.Fatal("no step across the DST change")
	}
	// a pinned item has no next change
	db.SetPin("main", 1)
	ch, _ = db.Channel("main")
	if _, _, ok := s.nextChange(ch, s.now()); ok {
		t.Fatal("a pinned item has no next change")
	}
	if untilLabel(15*time.Minute) != "15 min" || untilLabel(75*time.Minute) != "1 h 15 min" {
		t.Fatal("label")
	}
}

// Moving the daily change: today's picture stays until the new time, then the next one comes,
// and a "show now" picture lasts until the new time too.
func TestRotationTime(t *testing.T) {
	dir := t.TempDir()
	db, err := OpenDB(filepath.Join(dir, "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b", "c"} {
		db.AddItem(&Item{Kind: "text", Name: n, Params: []byte(`{}`)})
	}
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 1, 5, 0, 0, 0, loc)} // after 02:55: picture 1 is today's
	s, _ := NewServer(db, NewRenderer(db, dir, ""), Config{TZ: "Europe/Athens", Data: dir})
	s.clock = clock.now
	s.saveRotation("main", []Slide{{Item: 1}, {Item: 2}, {Item: 3}})
	ch, _ := db.Channel("main")
	show := func() int64 { r, _ := s.resolve(ch, s.now()); return r.Item }
	if show() != 1 {
		t.Fatalf("start: %d", show())
	}
	// 05:00 now; move the change to 08:00. Under the new time it is still "yesterday", but
	// today's picture must not step back.
	if err := s.setRotationTime("main", 8*60); err != nil {
		t.Fatal(err)
	}
	if show() != 1 {
		t.Fatalf("after moving the time: %d, want 1 kept", show())
	}
	if at, item, ok := s.nextChange(ch, s.now()); !ok || item != 2 || at.Format("Jan 2 15:04") != "Dec 1 08:00" {
		t.Fatalf("next change: %v %d %s", ok, item, at.Format("Jan 2 15:04"))
	}
	clock.t = time.Date(2026, 12, 1, 7, 59, 0, 0, loc)
	if show() != 1 {
		t.Fatal("07:59: still 1")
	}
	clock.t = time.Date(2026, 12, 1, 8, 0, 0, 0, loc)
	if show() != 2 {
		t.Fatalf("08:00: %d, want 2", show())
	}
	clock.t = time.Date(2026, 12, 2, 8, 0, 0, 0, loc)
	if show() != 3 {
		t.Fatalf("next day 08:00: %d, want 3", show())
	}
	// show now, then move the time later: it lasts until the new time
	// Dec 2 10:00, today's is 3; show 2 now (until 08:00 tomorrow), then move the change to
	// 21:30: it lasts until 21:30 tonight, not 08:00
	clock.t = time.Date(2026, 12, 2, 10, 0, 0, 0, loc)
	db.AddOverride("main", "", 2, s.now(), nextRotation(s.now(), 8*60))
	if show() != 2 {
		t.Fatalf("show now: %d", show())
	}
	s.setRotationTime("main", 21*60+30)
	clock.t = time.Date(2026, 12, 2, 21, 29, 0, 0, loc)
	if show() != 2 {
		t.Fatalf("show now should last until 21:30: %d", show())
	}
	clock.t = time.Date(2026, 12, 2, 21, 30, 0, 0, loc)
	if show() != 1 { // the rotation steps from 3 to 1 at 21:30
		t.Fatalf("after 21:30: %d, want 1", show())
	}
}

// Show now on one frame: only that frame changes; showing on all frames afterwards wins.
func TestShowNowOneFrame(t *testing.T) {
	dir := t.TempDir()
	db, err := OpenDB(filepath.Join(dir, "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b", "c"} {
		db.AddItem(&Item{Kind: "text", Name: n, Params: []byte(`{}`)})
	}
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 1, 10, 0, 0, 0, loc)}
	s, _ := NewServer(db, NewRenderer(db, dir, ""), Config{TZ: "Europe/Athens", Data: dir})
	s.clock = clock.now
	s.saveRotation("main", []Slide{{Item: 1}, {Item: 2}, {Item: 3}})
	ch, _ := db.Channel("main")
	on := func(frame string) int64 { r, _ := s.resolveFor(ch, frame, s.now()); return r.Item }
	until := nextRotation(s.now(), s.db.RotationMinute("main"))
	db.AddOverride("main", "brother", 3, s.now(), until)
	if on("brother") != 3 || on("me") != 1 || on("") != 1 {
		t.Fatalf("one frame: brother %d me %d channel %d", on("brother"), on("me"), on(""))
	}
	clock.t = clock.t.Add(time.Minute)
	db.AddOverride("main", "", 2, s.now(), until)
	if on("brother") != 2 || on("me") != 2 {
		t.Fatalf("all frames after: brother %d me %d", on("brother"), on("me"))
	}
	// stopping the "all frames" one: brother goes back to its own, me to the rotation
	ov, _ := db.ActiveOverrides("main", s.now().Unix())
	db.CancelOverride("main", ov[0].ID)
	if on("brother") != 3 || on("me") != 1 {
		t.Fatalf("after stopping all: brother %d me %d", on("brother"), on("me"))
	}
	db.AddOverride("main", "", 2, s.now(), until)
	clock.t = time.Date(2026, 12, 2, 3, 0, 0, 0, loc) // after the 02:55 change: all over
	if on("brother") != 2 || on("me") != 2 {          // the rotation's next picture is 2 as well
		t.Fatalf("next day: brother %d me %d", on("brother"), on("me"))
	}
	if o, _ := db.ActiveOverrides("main", s.now().Unix()); len(o) != 0 {
		t.Fatalf("overrides should have ended: %d", len(o))
	}
}
