package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAdminPagesRender(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 1, 10, 0, 0, 0, loc)}
	s, db, tok := newTestServer(t, clock)
	s.cfg.SessionKey = strings.Repeat("k", 40)
	db.SetNameEmail("parents", "Γονείς", "parents@example.com")
	checkin(t, s, tok, `{"power":"battery","battery_mv":3800,"battery_pct":70,"display":"not connected"}`)
	for i := 0; i < 12; i++ { // half a day of battery check-ins
		checkin(t, s, tok, `{"power":"battery","battery_mv":3800,"battery_pct":`+itoaT(70-i)+`,"rssi":-67,"ssid":"Home","channel":11,"wake":"timer","awake_ms":3900,"boot_count":`+itoaT(i)+`,"fw":"0.6.0"}`)
		clock.add(time.Hour)
	}
	s.notify("test", "", []string{"a@example.com"}, nil, "subject", "body")
	h := s.AdminHandler()
	cookie := &http.Cookie{Name: sessionCookie, Value: s.sign(time.Now().Add(time.Hour).Unix())}
	for path, want := range map[string][]string{
		"/":                        {"Γονείς", "59%", "class=\"ico\"", "last awake ", "display not connected"},
		"/frames":                  {"Γονείς", "parents@example.com", "Battery 3.80 V", "▂▄▆", "good", "days left", "<svg class=\"graph\"", "display not connected"},
		"/pictures":                {"Add pictures", "Send now", "changing at"},
		"/more":                    {"Library", "Notifications", "Firmware"},
		"/frames/parents/settings": {"Owner email", "09:00–21:00 every 60 min · 21:00–09:00 every 180 min"},
		"/notifications":           {"Email is off", "subject", "logged only"},
	} {
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != 200 {
			t.Fatalf("%s: HTTP %d", path, w.Code)
		}
		for _, x := range want {
			if !strings.Contains(body, x) {
				t.Errorf("%s: missing %q", path, x)
			}
		}
	}
	// saving settings changes the schedule the frame gets
	r := httptest.NewRequest("POST", "/frames/parents/settings", strings.NewReader("name=Γονείς&email=p@example.com&day_from=08:00&day_to=22:00&day_every=30&night_every=240"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if _, sched := db.FrameMeta("parents"); parseWakeSchedule(sched).Describe() != "08:00–22:00 every 30 min · 22:00–08:00 every 240 min" {
		t.Errorf("schedule not saved: %s (%d %s)", sched, w.Code, w.Header().Get("Location"))
	}
}

// A frame that was charging and went quiet is shown asleep on battery, not charging.
func TestUnpluggedShowsAsleep(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 1, 14, 14, 0, 0, loc)}
	s, db, tok := newTestServer(t, clock)
	checkin(t, s, tok, `{"power":"usb","battery_mv":4156,"battery_pct":95,"charging":true}`)
	f, _ := db.Frames()
	if c := s.frameCard(&f[0]); !c.Charging || c.Power != "USB" {
		t.Fatalf("just reported on USB: %+v", c)
	}
	clock.add(5 * time.Minute)
	if c := s.frameCard(&f[0]); c.Charging || c.Power != "battery" || !strings.HasPrefix(c.State, "asleep, next check-in") {
		t.Fatalf("quiet for 5 minutes: charging=%v power=%q state=%q", c.Charging, c.Power, c.State)
	}
}
