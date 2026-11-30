package main

import (
	"testing"
	"time"
)

func athens(t *testing.T) *time.Location {
	loc, err := time.LoadLocation("Europe/Athens")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestScheduleBoundaries(t *testing.T) {
	loc := athens(t)
	sc := defaultWake
	at := func(m time.Month, d, h, min int) time.Time { return time.Date(2026, m, d, h, min, 0, 0, loc) }
	cases := []struct{ now, want time.Time }{
		{at(11, 21, 8, 30), at(11, 21, 9, 0)},   // night -> the 09:00 boundary
		{at(11, 21, 9, 0), at(11, 21, 10, 0)},   // exactly 09:00: next is 10:00
		{at(11, 21, 9, 59), at(11, 21, 10, 0)},  // a minute before
		{at(11, 21, 20, 10), at(11, 21, 21, 0)}, // day -> the 21:00 boundary
		{at(11, 21, 21, 0), at(11, 22, 0, 0)},   // 21:00 -> midnight
		{at(11, 22, 0, 30), at(11, 22, 3, 0)},
		{at(11, 22, 3, 0), at(11, 22, 6, 0)},
		{at(11, 22, 6, 1), at(11, 22, 9, 0)}, // last night check -> 09:00
	}
	for _, c := range cases {
		if got := sc.Next(c.now); !got.Equal(c.want) {
			t.Errorf("Next(%s) = %s, want %s", c.now.Format("Jan 2 15:04"), got.Format("Jan 2 15:04 MST"), c.want.Format("Jan 2 15:04 MST"))
		}
	}
}

func TestScheduleDST(t *testing.T) {
	loc := athens(t)
	sc := defaultWake
	// DST starts Sun 28 Mar 2027: 03:00 EET jumps to 04:00 EEST. The 03:00 check does not exist,
	// so it moves to 04:00 EEST (the same instant as 03:00 would have been).
	got := sc.Next(time.Date(2027, 3, 28, 0, 30, 0, 0, loc))
	if got.Format("15:04 MST") != "04:00 EEST" {
		t.Errorf("spring forward: got %s", got.Format("Jan 2 15:04 MST"))
	}
	if n := sc.Next(got); n.Format("15:04 MST") != "06:00 EEST" {
		t.Errorf("after spring forward: got %s", n.Format("Jan 2 15:04 MST"))
	}
	// DST ends Sun 31 Oct 2027: 04:00 EEST goes back to 03:00 EET. Checks stay on the local
	// clock: 00:00 EEST -> 03:00 (once) -> 06:00 EET, with no 25-hour drift.
	n1 := sc.Next(time.Date(2027, 10, 31, 0, 30, 0, 0, loc))
	n2 := sc.Next(n1)
	if n1.Hour() != 3 || n2.Format("15:04 MST") != "06:00 EET" {
		t.Errorf("fall back: %s then %s", n1.Format("15:04 MST"), n2.Format("15:04 MST"))
	}
	// gaps are whole hours of real time
	if gap := n2.Sub(n1); gap != 3*time.Hour && gap != 4*time.Hour {
		t.Errorf("fall back gap %v", gap)
	}
}

func TestScheduleMissed(t *testing.T) {
	loc := athens(t)
	sc := defaultWake
	seen := time.Date(2026, 11, 21, 10, 0, 0, 0, loc)
	if n := sc.Missed(seen, seen.Add(70*time.Minute), 15*time.Minute); n != 0 {
		t.Errorf("11:10: %d missed, want 0 (11:00 is still within the 15 min grace)", n)
	}
	if n := sc.Missed(seen, seen.Add(80*time.Minute), 15*time.Minute); n != 1 {
		t.Errorf("11:20: %d missed, want 1", n)
	}
	if n := sc.Missed(seen, seen.Add(200*time.Minute), 15*time.Minute); n != 3 {
		t.Errorf("13:20: %d missed, want 3", n)
	}
}

func TestParseWakeSchedule(t *testing.T) {
	if parseWakeSchedule("").Describe() != defaultWake.Describe() {
		t.Error("empty should give the default")
	}
	if parseWakeSchedule(`{"windows":[{"from":0,"to":0,"every":1}]}`).Describe() != defaultWake.Describe() {
		t.Error("a 1-minute interval must be refused")
	}
	sc := parseWakeSchedule(`{"windows":[{"from":480,"to":1320,"every":30},{"from":1320,"to":480,"every":240}]}`)
	if sc.Describe() != "08:00–22:00 every 30 min · 22:00–08:00 every 240 min" {
		t.Error(sc.Describe())
	}
}
