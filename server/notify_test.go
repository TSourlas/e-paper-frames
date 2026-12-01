package main

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }

func newTestServer(t *testing.T, clock *fakeClock) (*Server, *DB, string) {
	dir := t.TempDir()
	db, err := OpenDB(filepath.Join(dir, "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	tok := "token-of-the-test-frame-0000000000000000000"
	db.UpsertFrame("parents", "Γονείς", tok)
	s, err := NewServer(db, NewRenderer(db, dir, ""), Config{TZ: "Europe/Athens", Data: dir, PublicURL: "https://x"})
	if err != nil {
		t.Fatal(err)
	}
	s.clock = clock.now
	s.mail = Mailer{Admin: "admin@example.com"} // no SMTP host: notifications are logged only
	return s, db, tok
}

func checkin(t *testing.T, s *Server, tok, body string) checkinResp {
	r := httptest.NewRequest("POST", "/v1/frame/parents/checkin", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	s.PublicHandler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("check-in: HTTP %d %s", w.Code, w.Body.String())
	}
	var resp checkinResp
	json.Unmarshal(w.Body.Bytes(), &resp)
	return resp
}

func lowMails(t *testing.T, db *DB) []Notification {
	ns, _ := db.Notifications(100)
	var out []Notification
	for _, n := range ns {
		if strings.HasPrefix(n.Kind, "low-battery") {
			out = append(out, n)
		}
	}
	return out
}

func TestLowBatteryMails(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 1, 10, 0, 0, 0, loc)}
	s, db, tok := newTestServer(t, clock)
	bat := func(pct int, charging bool) string {
		return `{"power":"battery","battery_mv":3700,"battery_pct":` + itoaT(pct) + `,"charging":` + map[bool]string{true: "true", false: "false"}[charging] +
			`,"rssi":-61,"ssid":"Home","channel":6,"wake":"timer","awake_ms":4200,"boot_count":12,"fw":"0.6.0"}`
	}

	// the setup page's name and email arrive with a check-in and come back in the reply
	resp := checkin(t, s, tok, `{"power":"battery","battery_mv":3900,"battery_pct":60,"portal":{"name":"Μαμά και μπαμπάς","email":"parents@example.com"}}`)
	if resp.Name != "Μαμά και μπαμπάς" || resp.Email != "parents@example.com" {
		t.Fatalf("portal values not stored: %+v", resp)
	}
	if got := time.Unix(resp.NextCheckAt, 0).In(loc).Format("15:04"); got != "11:00" {
		t.Errorf("next check at %s, want 11:00", got)
	}
	// a bad email is ignored, the name still applies
	checkin(t, s, tok, `{"power":"battery","battery_mv":3900,"battery_pct":60,"portal":{"name":"Γονείς","email":"not-an-email"}}`)
	if email, _ := db.FrameMeta("parents"); email != "" {
		t.Errorf("invalid email was stored: %q", email)
	}
	db.SetNameEmail("parents", "Γονείς", "parents@example.com")

	checkin(t, s, tok, bat(25, false))
	if n := len(lowMails(t, db)); n != 0 {
		t.Fatalf("25%%: %d mails", n)
	}
	checkin(t, s, tok, bat(19, false)) // crossing
	clock.add(time.Hour)
	checkin(t, s, tok, bat(18, false)) // still low: no second mail
	ms := lowMails(t, db)
	if len(ms) != 1 {
		t.Fatalf("after crossing: %d mails, want 1", len(ms))
	}
	m := ms[0]
	if m.To != "parents@example.com" || m.CC != "admin@example.com" || !strings.Contains(m.Subject, "«Γονείς»: η μπαταρία είναι 19%") ||
		!strings.Contains(m.Status, "logged only") {
		t.Errorf("mail: %+v", m)
	}
	clock.add(6 * 24 * time.Hour)
	checkin(t, s, tok, bat(12, false))
	if n := len(lowMails(t, db)); n != 1 {
		t.Fatalf("day 6: %d mails, want 1", n)
	}
	clock.add(25 * time.Hour) // more than 7 days after the first mail
	checkin(t, s, tok, bat(9, false))
	ms = lowMails(t, db)
	if len(ms) != 2 || ms[0].Kind != "low-battery-reminder" {
		t.Fatalf("day 7: %d mails (%v), want a reminder", len(ms), ms[0].Kind)
	}
	// charging: no mails; above 50 % resets
	checkin(t, s, tok, bat(30, true))
	checkin(t, s, tok, bat(55, true))
	if db.Alert("parents").LowActive {
		t.Fatal("not reset after charging above 50%")
	}
	checkin(t, s, tok, bat(19, false))
	if n := len(lowMails(t, db)); n != 3 {
		t.Fatalf("new crossing after reset: %d mails, want 3", n)
	}
}

func TestOfflineMail(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 1, 10, 0, 0, 0, loc)}
	s, db, tok := newTestServer(t, clock)
	db.SetNameEmail("parents", "Γονείς", "owner@example.com")
	db.SetAlert("parents", Alert{WelcomedAt: 1}) // welcomed already: only the offline email is under test
	checkin(t, s, tok, `{"power":"battery","battery_mv":3900,"battery_pct":60}`)
	clock.add(23 * time.Hour) // many check-ins missed, but not a day yet
	s.checkOffline(s.now())
	if ns, _ := db.Notifications(10); len(ns) != 0 {
		t.Fatalf("23 h: %d mails, want none", len(ns))
	}
	clock.add(time.Hour + time.Minute)
	s.checkOffline(s.now())
	s.checkOffline(s.now())
	ns, _ := db.Notifications(10)
	if len(ns) != 1 || ns[0].Kind != "offline" || ns[0].To != "owner@example.com" || ns[0].CC != "admin@example.com" ||
		!strings.Contains(ns[0].Subject, "Τρίτη 1/12 στις 10:00") {
		t.Fatalf("a day offline: %+v", ns)
	}
	checkin(t, s, tok, `{"power":"battery","battery_mv":3900,"battery_pct":60}`)
	s.checkOffline(s.now())
	if db.Alert("parents").OfflineActive {
		t.Error("offline flag not cleared after a check-in")
	}
}

// Welcome: once, at the first check-in that knows the owner's email; again after a new accept.
func TestWelcomeMail(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 1, 10, 0, 0, 0, loc)}
	s, db, tok := newTestServer(t, clock)
	count := func() int {
		n := 0
		ns, _ := db.Notifications(20)
		for _, x := range ns {
			if x.Kind == "welcome" {
				n++
			}
		}
		return n
	}
	checkin(t, s, tok, `{"power":"battery","battery_mv":3900,"battery_pct":60}`)
	if count() != 0 {
		t.Fatal("no email known yet: no welcome")
	}
	checkin(t, s, tok, `{"power":"battery","battery_mv":3900,"battery_pct":60,"portal":{"name":"Γονείς","email":"owner@example.com"}}`)
	checkin(t, s, tok, `{"power":"battery","battery_mv":3900,"battery_pct":60}`)
	if count() != 1 {
		t.Fatalf("welcome emails: %d, want 1", count())
	}
	ns, _ := db.Notifications(1)
	if ns[0].To != "owner@example.com" || !strings.Contains(ns[0].Subject, "Γονείς") || !strings.Contains(ns[0].Body, "02:55") {
		t.Errorf("welcome: %+v", ns[0])
	}
	db.ResetWelcome("parents") // accepted again
	checkin(t, s, tok, `{"power":"battery","battery_mv":3900,"battery_pct":60}`)
	if count() != 2 {
		t.Fatalf("after a new accept: %d welcome emails, want 2", count())
	}
}

func TestDaysLeft(t *testing.T) {
	var ss []Sample
	t0 := int64(1_800_000_000)
	ss = append(ss, Sample{At: t0 - 3600, MV: 4100, Pct: 90, Power: "usb", Charging: true})
	for h := 0; h <= 72; h += 3 { // 1 % per 3 hours = 8 %/day
		ss = append(ss, Sample{At: t0 + int64(h)*3600, MV: 3900, Pct: 80 - h/3, Power: "battery"})
	}
	d, ok := estimateDaysLeft(ss)
	if !ok || d < 6.5 || d > 7.5 { // 56 % left at 8 %/day
		t.Fatalf("days left = %.2f ok=%v, want about 8", d, ok)
	}
	if _, ok := estimateDaysLeft(ss[:3]); ok {
		t.Error("too little data should give no estimate")
	}
}

// The real readings of 21-22 Nov 2026: unplugged at 82 % (surface charge), a step overnight,
// then flat all day. Twelve hours must not produce an estimate, and two days of flat readings
// must give a long one.
func TestDaysLeftAfterCharge(t *testing.T) {
	t0 := int64(1_800_000_000)
	h := func(x float64) int64 { return t0 + int64(x*3600) }
	ss := []Sample{
		{At: h(-0.2), MV: 4100, Pct: 90, Power: "usb", Charging: true},
		{At: h(0), MV: 4054, Pct: 82, Power: "battery"}, {At: h(0.2), MV: 3964, Pct: 72, Power: "battery"},
		{At: h(1.2), MV: 3946, Pct: 69, Power: "battery"}, {At: h(4.2), MV: 3950, Pct: 70, Power: "battery"},
		{At: h(7.2), MV: 3942, Pct: 69, Power: "battery"}, {At: h(10.2), MV: 3916, Pct: 65, Power: "battery"},
	}
	for x := 13.2; x <= 21.2; x++ {
		ss = append(ss, Sample{At: h(x), MV: 3910, Pct: 65, Power: "battery"})
	}
	if d, ok := estimateDaysLeft(ss); ok {
		t.Errorf("21 hours after a charge gave an estimate: %.1f days", d)
	}
	for x := 22.2; x <= 60; x++ { // a further day and a half, one point lower
		pct := 65
		if x > 40 {
			pct = 64
		}
		ss = append(ss, Sample{At: h(x), MV: 3905, Pct: pct, Power: "battery"})
	}
	if d, ok := estimateDaysLeft(ss); !ok || d < 20 {
		t.Errorf("flat readings: %.1f days ok=%v, want weeks", d, ok)
	}
}

func itoaT(n int) string { return strconv.Itoa(n) }

func TestEmptyFrameNoOfflineMail(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 1, 10, 0, 0, 0, loc)}
	s, db, tok := newTestServer(t, clock)
	checkin(t, s, tok, `{"power":"battery","battery_mv":3600,"battery_pct":4}`)
	clock.add(48 * time.Hour)
	s.checkOffline(s.now())
	for _, n := range func() []Notification { ns, _ := db.Notifications(10); return ns }() {
		if n.Kind == "offline" {
			t.Fatal("an empty frame must not trigger the offline mail")
		}
	}
	f, _ := db.Frames()
	if c := s.frameCard(&f[0]); !strings.Contains(c.State, "battery empty") || c.Missed {
		t.Errorf("card: %q missed=%v", c.State, c.Missed)
	}
}

// Charged: one email once the battery has sat at full voltage on USB for an hour; unplugging
// resets it for the next charge.
func TestChargedMail(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 1, 10, 0, 0, 0, loc)}
	s, db, tok := newTestServer(t, clock)
	db.SetNameEmail("parents", "Γονείς", "owner@example.com")
	db.SetAlert("parents", Alert{WelcomedAt: 1})
	charged := func() int {
		n := 0
		ns, _ := db.Notifications(50)
		for _, x := range ns {
			if x.Kind == "charged" {
				n++
			}
		}
		return n
	}
	plug := func(mv int) { // an always-on report; history keeps one every 5 minutes
		checkin(t, s, tok, `{"power":"usb","battery_mv":`+itoaT(mv)+`,"battery_pct":95,"charging":true}`)
		s.checkCharged(s.now())
		clock.add(5 * time.Minute)
	}
	for _, mv := range []int{4030, 4070, 4110, 4140, 4160, 4174, 4186, 4196} { // still climbing
		plug(mv)
	}
	if charged() != 0 {
		t.Fatal("still rising: no email yet")
	}
	for _, mv := range []int{4204, 4206, 4205, 4206, 4206} { // steady at the top for 20 minutes
		plug(mv)
	}
	if charged() != 1 {
		t.Fatalf("steady for 20 minutes: %d emails, want 1", charged())
	}
	ns, _ := db.Notifications(1)
	if ns[0].To != "owner@example.com" || !strings.Contains(ns[0].Subject, "γέμισε") {
		t.Errorf("email: %+v", ns[0])
	}
	plug(4206)
	plug(4205)
	if charged() != 1 {
		t.Fatal("one email per charge")
	}
	checkin(t, s, tok, `{"power":"battery","battery_mv":4150,"battery_pct":97}`) // unplugged
	s.checkCharged(s.now())
	if db.Alert("parents").FullActive {
		t.Error("unplugging should reset it")
	}
}
