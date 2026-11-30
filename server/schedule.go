package main

import (
	"encoding/json"
	"fmt"
	"time"
)

// When a frame on battery wakes up. The server works out the next check-in and sends it with
// every state response; the frame sleeps until then. Times are local (Europe/Athens, with DST).
//
// A schedule is a list of windows. Inside a window, check-ins fall on From + k*Every, so the
// default night window gives 21:00, 00:00, 03:00, 06:00 and the day window every full hour.
type Window struct {
	From  int `json:"from"`  // minutes after midnight
	To    int `json:"to"`    // exclusive; To <= From means the window runs past midnight
	Every int `json:"every"` // minutes
}

type WakeSchedule struct {
	Windows []Window `json:"windows"`
}

var defaultWake = WakeSchedule{Windows: []Window{
	{From: 9 * 60, To: 21 * 60, Every: 60},  // 09:00–21:00 every hour
	{From: 21 * 60, To: 9 * 60, Every: 180}, // 21:00–09:00 every 3 hours
}}

func parseWakeSchedule(s string) WakeSchedule {
	var sc WakeSchedule
	if s == "" || json.Unmarshal([]byte(s), &sc) != nil || len(sc.Windows) == 0 {
		return defaultWake
	}
	for _, w := range sc.Windows {
		if w.Every < 5 || w.From < 0 || w.From >= 1440 || w.To < 0 || w.To > 1440 {
			return defaultWake
		}
	}
	return sc
}

func (sc WakeSchedule) String() string {
	b, _ := json.Marshal(sc)
	return string(b)
}

// Next is the first scheduled check-in at least a minute after now. time.Date normalises
// times that do not exist (the hour skipped when DST starts) to the next valid instant.
func (sc WakeSchedule) Next(now time.Time) time.Time {
	var best time.Time
	min := now.Add(time.Minute)
	for d := -1; d <= 2; d++ {
		for _, w := range sc.Windows {
			end := w.To
			if end <= w.From {
				end += 1440
			}
			for m := w.From; m < end; m += w.Every {
				t := time.Date(now.Year(), now.Month(), now.Day()+d, 0, m, 0, 0, now.Location())
				if !t.Before(min) && (best.IsZero() || t.Before(best)) {
					best = t
				}
			}
		}
	}
	return best
}

// Missed counts scheduled check-ins between since and now, ignoring the last grace period
// (a frame is "late" only once a check-in is more than grace overdue).
func (sc WakeSchedule) Missed(since, now time.Time, grace time.Duration) int {
	n := 0
	t := since
	for i := 0; i < 200; i++ {
		t = sc.Next(t)
		if t.Add(grace).After(now) {
			break
		}
		n++
	}
	return n
}

// Describe for the admin page, e.g. "09:00–21:00 every 60 min · 21:00–09:00 every 180 min".
func (sc WakeSchedule) Describe() string {
	out := ""
	for i, w := range sc.Windows {
		if i > 0 {
			out += " · "
		}
		out += fmt.Sprintf("%s–%s every %d min", hhmm(w.From), hhmm(w.To%1440), w.Every)
	}
	return out
}
