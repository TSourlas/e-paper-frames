package main

// Email: low-battery mails to a frame's owner (copy to the admin) and offline mails to the
// admin. SMTP comes from /etc/frames/frames.env; with no FRAMES_SMTP_HOST the server only logs
// what it would have sent and lists it under Notifications.

import (
	"crypto/rand"
	"crypto/tls"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

type Mailer struct {
	Host, User, Pass, From, Admin string
	Port                          int
}

func mailerFromEnv() Mailer {
	port, _ := strconv.Atoi(env("FRAMES_SMTP_PORT", "587"))
	return Mailer{Host: env("FRAMES_SMTP_HOST", ""), Port: port, User: env("FRAMES_SMTP_USER", ""),
		Pass: env("FRAMES_SMTP_PASS", ""), From: env("FRAMES_SMTP_FROM", ""), Admin: env("FRAMES_ADMIN_EMAIL", "")}
}

func (m Mailer) Enabled() bool { return m.Host != "" && m.From != "" }

func validEmail(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && strings.Contains(s[strings.LastIndex(s, "@"):], ".")
}

func randRead(b []byte) { rand.Read(b) }

// Send uses implicit TLS on port 465 and STARTTLS otherwise.
func (m Mailer) Send(to, cc []string, e Email) error {
	addr := net.JoinHostPort(m.Host, strconv.Itoa(m.Port))
	var c *smtp.Client
	var err error
	if m.Port == 465 {
		conn, e := tls.DialWithDialer(&net.Dialer{Timeout: 20 * time.Second}, "tcp", addr, &tls.Config{ServerName: m.Host})
		if e != nil {
			return e
		}
		c, err = smtp.NewClient(conn, m.Host)
	} else {
		conn, e := net.DialTimeout("tcp", addr, 20*time.Second)
		if e != nil {
			return e
		}
		c, err = smtp.NewClient(conn, m.Host)
		if err == nil {
			if ok, _ := c.Extension("STARTTLS"); ok {
				err = c.StartTLS(&tls.Config{ServerName: m.Host})
			} else {
				err = fmt.Errorf("%s does not offer STARTTLS; refusing to send the password in clear", m.Host)
			}
		}
	}
	if err != nil {
		return err
	}
	defer c.Close()
	if m.User != "" {
		if err := c.Auth(smtp.PlainAuth("", m.User, m.Pass, m.Host)); err != nil {
			return err
		}
	}
	from := m.From
	if a, err := mail.ParseAddress(m.From); err == nil {
		from = a.Address
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, r := range append(append([]string{}, to...), cc...) {
		if err := c.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(m.message(to, cc, e)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// notify sends (or, without SMTP, records) one email and keeps it under Notifications.
func (s *Server) notify(kind, frame string, to, cc []string, subject, body string) {
	n := Notification{At: s.now().Unix(), Frame: frame, Kind: kind, To: strings.Join(to, ", "), CC: strings.Join(cc, ", "),
		Subject: subject, Body: body}
	switch {
	case len(to) == 0:
		n.Status, n.Error = "not sent", "no recipient (set the owner email or FRAMES_ADMIN_EMAIL)"
	case !s.mail.Enabled():
		n.Status = "logged only (SMTP not configured)"
	default:
		// in the background: the frame that triggered it is waiting for its check-in reply
		e := s.composeEmail(kind, frame, subject, body)
		go func() {
			if err := s.sendMail(to, cc, e); err != nil {
				n.Status, n.Error = "failed", err.Error()
			} else {
				n.Status = "sent"
			}
			s.record(n)
		}()
		return
	}
	s.record(n)
}

func (s *Server) record(n Notification) {
	slog.Info("notification", "kind", n.Kind, "frame", n.Frame, "to", n.To, "cc", n.CC, "subject", n.Subject, "status", n.Status, "error", n.Error)
	if err := s.db.AddNotification(n); err != nil {
		slog.Error("store notification", "err", err)
	}
}

// ---------------------------------------------------------------- alerts

const (
	lowBelow     = 20
	lowResetOver = 50
	lowReminder  = 7 * 24 * time.Hour
)

func (s *Server) recipients(ownerEmail string) (to, cc []string) {
	if ownerEmail != "" {
		to = []string{ownerEmail}
		if s.mail.Admin != "" && s.mail.Admin != ownerEmail {
			cc = []string{s.mail.Admin}
		}
	} else if s.mail.Admin != "" {
		to = []string{s.mail.Admin}
	}
	return
}

// checkLowBattery runs on every battery report: once per crossing below 20 %, a reminder every
// 7 days while it stays below, reset once charged above 50 %.
func (s *Server) checkLowBattery(f *Frame, st Status) {
	if st.BatteryMV == 0 {
		return
	}
	now := s.now()
	a := s.db.Alert(f.ID)
	pct := st.BatteryPct
	switch {
	case a.LowActive && pct > lowResetOver:
		a.LowActive = false
		s.db.SetAlert(f.ID, a)
		slog.Info("low battery reset", "frame", f.ID, "pct", pct)
	case pct < lowBelow && !st.Charging && st.Power != "usb":
		reminder := a.LowActive && now.Sub(time.Unix(a.LowMailedAt, 0)) >= lowReminder
		if a.LowActive && !reminder {
			return
		}
		email, _ := s.db.FrameMeta(f.ID)
		to, cc := s.recipients(email)
		subject, body := s.lowBatteryText(f, pct)
		kind := "low-battery"
		if reminder {
			kind = "low-battery-reminder"
		}
		s.notify(kind, f.ID, to, cc, subject, body)
		a.LowActive, a.LowMailedAt = true, now.Unix()
		s.db.SetAlert(f.ID, a)
	}
}

// checkOffline: the owner (and the admin) hear once a frame has not checked in for a day; reset
// when it is heard from again. A frame showing "charge me" is skipped: it had the low-battery
// emails and sleeps until charged.
func (s *Server) checkOffline(now time.Time) {
	frames, err := s.db.Frames()
	if err != nil {
		return
	}
	for i := range frames {
		f := &frames[i]
		if f.Status != "active" {
			continue
		}
		s.mu.Lock()
		st := *s.status(f.ID)
		s.mu.Unlock()
		if st.LastSeen == 0 || batteryEmpty(st) {
			continue
		}
		a := s.db.Alert(f.ID)
		away := now.Sub(time.Unix(st.LastSeen, 0))
		switch {
		case away >= offlineAfter && !a.OfflineActive:
			email, _ := s.db.FrameMeta(f.ID)
			to, cc := s.recipients(email)
			subject, body := s.offlineText(f, st)
			s.notify("offline", f.ID, to, cc, subject, body)
			a.OfflineActive, a.OfflineMailedAt = true, now.Unix()
			s.db.SetAlert(f.ID, a)
		case away < offlineAfter && a.OfflineActive:
			a.OfflineActive = false
			s.db.SetAlert(f.ID, a)
			slog.Info("frame back online", "frame", f.ID)
		}
	}
}

const offlineAfter = 24 * time.Hour

// checkWelcome: once an accepted frame has checked in with its owner's email, the owner gets
// the welcome email, once.
func (s *Server) checkWelcome(f *Frame) {
	a := s.db.Alert(f.ID)
	if a.WelcomedAt != 0 {
		return
	}
	email, _ := s.db.FrameMeta(f.ID)
	if email == "" {
		return
	}
	a.WelcomedAt = s.now().Unix()
	s.db.SetAlert(f.ID, a)
	to, cc := s.recipients(email)
	subject, body := s.welcomeText(f)
	s.notify("welcome", f.ID, to, cc, subject, body)
}

// ---------------------------------------------------------------- the three emails' words

var elWeekdays = [...]string{"Κυριακή", "Δευτέρα", "Τρίτη", "Τετάρτη", "Πέμπτη", "Παρασκευή", "Σάββατο"}

// elWhen: "Τρίτη 24/11 στις 13:00"
func elWhen(t time.Time) string {
	return fmt.Sprintf("%s %d/%d στις %s", elWeekdays[t.Weekday()], t.Day(), int(t.Month()), t.Format("15:04"))
}

func (s *Server) welcomeText(f *Frame) (subject, body string) {
	at := hhmm(s.db.RotationMinute(f.Channel))
	subject = fmt.Sprintf("Η κορνίζα «%s» είναι έτοιμη", f.Name)
	body = fmt.Sprintf("Η κορνίζα «%s» συνδέθηκε. Σε λίγο δείχνει την πρώτη της φωτογραφία.\n", f.Name) +
		fmt.Sprintf("Κάθε μέρα στις %s αλλάζει φωτογραφία μόνη της. Ανάμεσα κοιμάται, γι' αυτό η μπαταρία κρατάει μήνες, και η εικόνα μένει στην οθόνη χωρίς ρεύμα.\n", at) +
		"Θα σου γράψουμε όταν η μπαταρία πέσει κάτω από 20% ή αν η κορνίζα χαθεί από το Wi-Fi για μία μέρα.\n" +
		"Ένα πάτημα σε κουμπί τη φρεσκάρει αμέσως. Για να αλλάξεις Wi-Fi, κράτα πατημένο το δεξί κουμπί για 10 δευτερόλεπτα και ακολούθησε τις οδηγίες στην οθόνη.\n"
	return
}

func (s *Server) lowBatteryText(f *Frame, pct int) (subject, body string) {
	days := "λίγες"
	if d, ok := s.daysLeft(f.ID); ok {
		days = fmt.Sprintf("%d", int(math.Max(1, math.Round(d))))
	}
	subject = fmt.Sprintf("«%s»: η μπαταρία είναι %d%%", f.Name, pct)
	body = fmt.Sprintf("Η κορνίζα «%s» έχει %d%% μπαταρία, για περίπου %s μέρες ακόμα.\n", f.Name, pct, days) +
		"Σύνδεσέ τη με ένα καλώδιο USB-C για μερικές ώρες. Όσο φορτίζει, συνεχίζει να δουλεύει κανονικά.\n"
	return
}

func (s *Server) chargedText(f *Frame) (subject, body string) {
	subject = fmt.Sprintf("«%s»: η μπαταρία γέμισε, βγάλε το καλώδιο", f.Name)
	body = fmt.Sprintf("Η κορνίζα «%s» φόρτισε. Μπορείς να βγάλεις το καλώδιο USB-C: με γεμάτη μπαταρία δουλεύει για μήνες.\n", f.Name) +
		"Αν μείνει συνδεδεμένη δεν παθαίνει τίποτα, ο φορτιστής σταματάει μόνος του.\n"
	return
}

func (s *Server) offlineText(f *Frame, st Status) (subject, body string) {
	subject = fmt.Sprintf("«%s»: εκτός σύνδεσης από %s", f.Name, elWhen(time.Unix(st.LastSeen, 0).In(s.loc)))
	body = fmt.Sprintf("Η κορνίζα «%s» δεν έχει συνδεθεί από %s, οπότε δεν παίρνει νέες φωτογραφίες. Η τελευταία μένει στην οθόνη.\n",
		f.Name, elWhen(time.Unix(st.LastSeen, 0).In(s.loc))) +
		"Συνήθως φταίει το Wi-Fi: νέος router ή νέος κωδικός. Κράτα πατημένο το δεξί κουμπί για 10 δευτερόλεπτα και διάλεξε ξανά δίκτυο από το κινητό.\n" +
		"Αν το Wi-Fi δεν άλλαξε, σύνδεσέ τη με ένα καλώδιο USB-C: μπορεί να άδειασε η μπαταρία.\n"
	return
}

// checkCharged: a frame on a charger whose battery has sat at full voltage for an hour gets
// one "charged, you can unplug it" email per charge. The board cannot read the charger's
// "done" signal (its lines are not wired to the ESP32), so full is judged from the voltage:
// at or above 4.15 V and steady (within 12 mV) for 20 minutes. Unplugging resets it. Since 0.6.6
// a frame goes to sleep after 30 minutes at the top, so the email has to come first.
func (s *Server) checkCharged(now time.Time) {
	frames, err := s.db.Frames()
	if err != nil {
		return
	}
	for i := range frames {
		f := &frames[i]
		if f.Status != "active" {
			continue
		}
		s.mu.Lock()
		st := *s.status(f.ID)
		s.mu.Unlock()
		a := s.db.Alert(f.ID)
		if st.Power != "usb" {
			if a.FullActive && st.Power == "battery" {
				a.FullActive = false
				s.db.SetAlert(f.ID, a)
			}
			continue
		}
		if a.FullActive || !chargedFull(s.samplesSince(f.ID, now.Add(-chargedSteady))) {
			continue
		}
		email, _ := s.db.FrameMeta(f.ID)
		to, cc := s.recipients(email)
		subject, body := s.chargedText(f)
		s.notify("charged", f.ID, to, cc, subject, body)
		a.FullActive, a.FullMailedAt = true, now.Unix()
		s.db.SetAlert(f.ID, a)
	}
}

const (
	chargedSteady = 20 * time.Minute
	chargedMV     = 4150
	chargedSpread = 12
)

func (s *Server) samplesSince(frame string, t time.Time) []Sample {
	ss, _ := s.db.Samples(frame, t.Unix())
	return ss
}

// chargedFull: every reading of the last 20 minutes on USB, at least 3 of them spanning 15
// minutes, all at or above 4.15 V and within 12 mV of each other.
func chargedFull(ss []Sample) bool {
	if len(ss) < 3 || ss[len(ss)-1].At-ss[0].At < 15*60 {
		return false
	}
	lo, hi := ss[0].MV, ss[0].MV
	for _, x := range ss {
		if x.Power != "usb" || x.MV < chargedMV {
			return false
		}
		lo, hi = min(lo, x.MV), max(hi, x.MV)
	}
	return hi-lo <= chargedSpread
}

func (s *Server) alertLoop() {
	for range time.Tick(5 * time.Minute) {
		s.checkOffline(s.now())
		s.checkCharged(s.now())
		s.db.PruneSamples(s.now())
	}
}

// batteryEmpty: the frame said it is below 5 % on battery; it shows "charge me" and only looks
// for a charger every hour, without checking in.
func batteryEmpty(st Status) bool {
	return st.Power == "battery" && st.BatteryMV > 0 && st.BatteryPct < 5
}

// ---------------------------------------------------------------- battery estimate

// daysLeft fits a line through the battery percentage since the last charge and extrapolates
// to 0 %. A battery reads high for hours after charging and the percentage moves in steps of
// about 5 % for 30-40 mV, so the first hours are skipped and it waits for two days of readings;
// on 2026-11-22 a 12-hour window gave "5 days" for a frame that then held steady all day.
func (s *Server) daysLeft(frame string) (float64, bool) {
	samples, err := s.db.Samples(frame, s.now().Add(-30*24*time.Hour).Unix())
	if err != nil {
		return 0, false
	}
	return estimateDaysLeft(samples)
}

const (
	settleAfterCharge = 4 * 3600  // seconds after unplugging before readings count
	estimateSpan      = 48 * 3600 // seconds of settled readings before an estimate
)

func estimateDaysLeft(samples []Sample) (float64, bool) {
	// keep battery readings only, then walk back to the last charge
	var pts []Sample
	for _, x := range samples {
		if x.MV > 0 {
			pts = append(pts, x)
		}
	}
	start := 0
	for i := len(pts) - 1; i > 0; i-- {
		if pts[i].Charging || pts[i].Power == "usb" || pts[i].Pct >= pts[i-1].Pct+5 {
			start = i
			break
		}
	}
	seg := pts[start:]
	if len(seg) > 0 {
		settled := seg[0].At + settleAfterCharge
		for len(seg) > 0 && (seg[0].Charging || seg[0].Power == "usb" || seg[0].At < settled) {
			seg = seg[1:]
		}
	}
	if len(seg) < 3 {
		return 0, false
	}
	first, last := seg[0], seg[len(seg)-1]
	if last.At-first.At < estimateSpan || first.Pct-last.Pct < 2 {
		return 0, false
	}
	// least squares: pct = a + b*hours
	var n, sx, sy, sxx, sxy float64
	for _, x := range seg {
		h := float64(x.At-first.At) / 3600
		n++
		sx += h
		sy += float64(x.Pct)
		sxx += h * h
		sxy += h * float64(x.Pct)
	}
	b := (n*sxy - sx*sy) / (n*sxx - sx*sx)
	if b >= 0 || math.IsNaN(b) {
		return 0, false
	}
	return float64(last.Pct) / (-b * 24), true
}
