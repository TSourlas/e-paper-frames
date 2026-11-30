package main

// Storage for battery-mode telemetry, owner emails, wake schedules, notifications and alert
// state. All schema changes are additive, so an older server binary still runs on this database.

import (
	"database/sql"
	"time"
)

func (d *DB) columns(table string) map[string]bool {
	cols := map[string]bool{}
	rows, err := d.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return cols
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk)
		cols[name] = true
	}
	return cols
}

func (d *DB) addColumns(table string, defs [][2]string) error {
	have := d.columns(table)
	for _, c := range defs {
		if !have[c[0]] {
			if _, err := d.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + c[0] + ` ` + c[1]); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *DB) migrateTelemetry() error {
	if err := d.addColumns("frames", [][2]string{
		{"owner_email", "TEXT NOT NULL DEFAULT ''"},
		{"wake_schedule", "TEXT NOT NULL DEFAULT ''"}, // JSON; empty = the default schedule
	}); err != nil {
		return err
	}
	if err := d.addColumns("overrides", [][2]string{
		{"frame", "TEXT NOT NULL DEFAULT ''"}, // '' = every frame on the channel, else one frame's id
	}); err != nil {
		return err
	}
	if err := d.addColumns("channels", [][2]string{
		{"rot_item", "INTEGER NOT NULL DEFAULT 0"},     // daily rotation: today's picture
		{"rot_day", "INTEGER NOT NULL DEFAULT 0"},      // and the rotation day it became current
		{"rot_minute", "INTEGER NOT NULL DEFAULT 175"}, // when the daily change happens, minutes after midnight (02:55)
	}); err != nil {
		return err
	}
	if err := d.addColumns("frame_status", [][2]string{
		{"ssid", "TEXT NOT NULL DEFAULT ''"}, {"channel", "INTEGER NOT NULL DEFAULT 0"},
		{"charging", "INTEGER NOT NULL DEFAULT 0"}, {"power", "TEXT NOT NULL DEFAULT ''"},
		{"wake", "TEXT NOT NULL DEFAULT ''"}, {"awake_ms", "INTEGER NOT NULL DEFAULT 0"},
		{"boot_count", "INTEGER NOT NULL DEFAULT 0"}, {"next_check_at", "INTEGER NOT NULL DEFAULT 0"},
		{"display", "TEXT NOT NULL DEFAULT ''"},
	}); err != nil {
		return err
	}
	_, err := d.Exec(`
CREATE TABLE IF NOT EXISTS telemetry(
  frame TEXT NOT NULL, at INTEGER NOT NULL, power TEXT, battery_mv INTEGER, battery_pct INTEGER, charging INTEGER,
  rssi INTEGER, ssid TEXT, channel INTEGER, fw TEXT, wake TEXT, awake_ms INTEGER, boot_count INTEGER, last_error TEXT
);
CREATE INDEX IF NOT EXISTS telemetry_frame_at ON telemetry(frame, at);
CREATE TABLE IF NOT EXISTS notifications(
  id INTEGER PRIMARY KEY, at INTEGER NOT NULL, frame TEXT, kind TEXT NOT NULL,
  to_addr TEXT NOT NULL, cc_addr TEXT NOT NULL DEFAULT '', subject TEXT NOT NULL, body TEXT NOT NULL,
  status TEXT NOT NULL, error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS alerts(
  frame TEXT PRIMARY KEY, low_active INTEGER NOT NULL DEFAULT 0, low_mailed_at INTEGER NOT NULL DEFAULT 0,
  offline_active INTEGER NOT NULL DEFAULT 0, offline_mailed_at INTEGER NOT NULL DEFAULT 0
);`)
	if err != nil {
		return err
	}
	// the welcome email goes once per accepted frame; frames running before it existed count as
	// welcomed, so they get no surprise email
	if err := d.addColumns("alerts", [][2]string{
		{"full_active", "INTEGER NOT NULL DEFAULT 0"}, {"full_mailed_at", "INTEGER NOT NULL DEFAULT 0"},
	}); err != nil {
		return err
	}
	if !d.columns("alerts")["welcomed_at"] {
		if _, err := d.Exec(`ALTER TABLE alerts ADD COLUMN welcomed_at INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
		_, err = d.Exec(`INSERT INTO alerts(frame, welcomed_at) SELECT id, strftime('%s','now') FROM frames WHERE status='active'
		  ON CONFLICT(frame) DO UPDATE SET welcomed_at=excluded.welcomed_at`)
	}
	return err
}

// ---------------------------------------------------------------- frames: owner and schedule

func (d *DB) FrameMeta(id string) (email, schedule string) {
	d.QueryRow(`SELECT owner_email, wake_schedule FROM frames WHERE id=?`, id).Scan(&email, &schedule)
	return
}

func (d *DB) SetFrameMeta(id, name, email, schedule string) error {
	_, err := d.Exec(`UPDATE frames SET name=?, owner_email=?, wake_schedule=? WHERE id=?`, name, email, schedule, id)
	return err
}

func (d *DB) SetNameEmail(id, name, email string) error {
	_, err := d.Exec(`UPDATE frames SET name=CASE WHEN ?<>'' THEN ? ELSE name END, owner_email=? WHERE id=?`, name, name, email, id)
	return err
}

// ---------------------------------------------------------------- status extras

func (d *DB) SaveStatusExtras(s *Status) error {
	_, err := d.Exec(`UPDATE frame_status SET ssid=?, channel=?, charging=?, power=?, wake=?, awake_ms=?, boot_count=?, next_check_at=?, display=? WHERE frame=?`,
		s.SSID, s.Channel, b2i(s.Charging), s.Power, s.Wake, s.AwakeMS, s.BootCount, s.NextCheckAt, s.Display, s.Frame)
	return err
}

func (d *DB) LoadStatusExtras(st map[string]*Status) {
	rows, err := d.Query(`SELECT frame, ssid, channel, charging, power, wake, awake_ms, boot_count, next_check_at, display FROM frame_status`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var x Status
		var ch int
		if rows.Scan(&id, &x.SSID, &x.Channel, &ch, &x.Power, &x.Wake, &x.AwakeMS, &x.BootCount, &x.NextCheckAt, &x.Display) == nil && st[id] != nil {
			s := st[id]
			s.SSID, s.Channel, s.Charging, s.Power, s.Wake, s.AwakeMS, s.BootCount, s.NextCheckAt, s.Display =
				x.SSID, x.Channel, ch == 1, x.Power, x.Wake, x.AwakeMS, x.BootCount, x.NextCheckAt, x.Display
		}
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------- telemetry history

type Sample struct {
	At        int64
	Power     string
	MV, Pct   int
	Charging  bool
	RSSI      int
	SSID, FW  string
	Wake      string
	AwakeMS   int64
	BootCount int64
	LastError string
	Channel   int
}

func (d *DB) AddSample(frame string, s Sample) error {
	_, err := d.Exec(`INSERT INTO telemetry(frame, at, power, battery_mv, battery_pct, charging, rssi, ssid, channel, fw, wake, awake_ms, boot_count, last_error)
	  VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, frame, s.At, s.Power, s.MV, s.Pct, b2i(s.Charging), s.RSSI, s.SSID, s.Channel, s.FW, s.Wake, s.AwakeMS, s.BootCount, s.LastError)
	return err
}

func (d *DB) LastSampleAt(frame string) (at int64) {
	d.QueryRow(`SELECT COALESCE(MAX(at),0) FROM telemetry WHERE frame=?`, frame).Scan(&at)
	return
}

func (d *DB) Samples(frame string, since int64) ([]Sample, error) {
	rows, err := d.Query(`SELECT at, COALESCE(power,''), COALESCE(battery_mv,0), COALESCE(battery_pct,0), COALESCE(charging,0), COALESCE(rssi,0),
	  COALESCE(ssid,''), COALESCE(channel,0), COALESCE(fw,''), COALESCE(wake,''), COALESCE(awake_ms,0), COALESCE(boot_count,0), COALESCE(last_error,'')
	  FROM telemetry WHERE frame=? AND at>=? ORDER BY at`, frame, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Sample
	for rows.Next() {
		var s Sample
		var ch int
		if err := rows.Scan(&s.At, &s.Power, &s.MV, &s.Pct, &ch, &s.RSSI, &s.SSID, &s.Channel, &s.FW, &s.Wake, &s.AwakeMS, &s.BootCount, &s.LastError); err != nil {
			return nil, err
		}
		s.Charging = ch == 1
		out = append(out, s)
	}
	return out, rows.Err()
}

// PruneSamples keeps 90 days.
func (d *DB) PruneSamples(now time.Time) {
	d.Exec(`DELETE FROM telemetry WHERE at < ?`, now.Add(-90*24*time.Hour).Unix())
}

// ---------------------------------------------------------------- notifications and alerts

type Notification struct {
	ID                                 int64
	At                                 int64
	Frame, Kind, To, CC, Subject, Body string
	Status, Error                      string
}

func (d *DB) AddNotification(n Notification) error {
	_, err := d.Exec(`INSERT INTO notifications(at, frame, kind, to_addr, cc_addr, subject, body, status, error) VALUES(?,?,?,?,?,?,?,?,?)`,
		n.At, n.Frame, n.Kind, n.To, n.CC, n.Subject, n.Body, n.Status, n.Error)
	return err
}

func (d *DB) Notifications(limit int) ([]Notification, error) {
	rows, err := d.Query(`SELECT id, at, COALESCE(frame,''), kind, to_addr, cc_addr, subject, body, status, error FROM notifications ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.At, &n.Frame, &n.Kind, &n.To, &n.CC, &n.Subject, &n.Body, &n.Status, &n.Error); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

type Alert struct {
	LowActive       bool
	LowMailedAt     int64
	OfflineActive   bool
	OfflineMailedAt int64
	WelcomedAt      int64 // 0 = the welcome email is still to come
	FullActive      bool  // the "charged, unplug it" email went out for this charge
	FullMailedAt    int64
}

func (d *DB) Alert(frame string) Alert {
	var a Alert
	var low, off, full int
	d.QueryRow(`SELECT low_active, low_mailed_at, offline_active, offline_mailed_at, welcomed_at, full_active, full_mailed_at FROM alerts WHERE frame=?`, frame).
		Scan(&low, &a.LowMailedAt, &off, &a.OfflineMailedAt, &a.WelcomedAt, &full, &a.FullMailedAt)
	a.LowActive, a.OfflineActive, a.FullActive = low == 1, off == 1, full == 1
	return a
}

func (d *DB) SetAlert(frame string, a Alert) error {
	_, err := d.Exec(`INSERT INTO alerts(frame, low_active, low_mailed_at, offline_active, offline_mailed_at, welcomed_at, full_active, full_mailed_at)
	  VALUES(?,?,?,?,?,?,?,?)
	  ON CONFLICT(frame) DO UPDATE SET low_active=excluded.low_active, low_mailed_at=excluded.low_mailed_at,
	  offline_active=excluded.offline_active, offline_mailed_at=excluded.offline_mailed_at, welcomed_at=excluded.welcomed_at,
	  full_active=excluded.full_active, full_mailed_at=excluded.full_mailed_at`,
		frame, b2i(a.LowActive), a.LowMailedAt, b2i(a.OfflineActive), a.OfflineMailedAt, a.WelcomedAt, b2i(a.FullActive), a.FullMailedAt)
	return err
}

// ResetWelcome: a frame was (re)accepted; its owner gets the welcome email at its next check-in.
func (d *DB) ResetWelcome(frame string) error {
	_, err := d.Exec(`INSERT INTO alerts(frame, welcomed_at) VALUES(?, 0) ON CONFLICT(frame) DO UPDATE SET welcomed_at=0`, frame)
	return err
}

// ---------------------------------------------------------------- daily rotation

func (d *DB) Rotation(channel string) (item, day int64) {
	d.QueryRow(`SELECT rot_item, rot_day FROM channels WHERE id=?`, channel).Scan(&item, &day)
	return
}

// RotationMinute: the daily change time, minutes after midnight local time.
func (d *DB) RotationMinute(channel string) int {
	m := defaultRotationMinute
	d.QueryRow(`SELECT rot_minute FROM channels WHERE id=?`, channel).Scan(&m)
	if m < 0 || m >= 24*60 {
		m = defaultRotationMinute
	}
	return m
}

// SetRotationTime changes the daily change time and keeps today's picture: it stays current
// until the next change at the new time.
func (d *DB) SetRotationTime(channel string, minute int, item, day int64) error {
	_, err := d.Exec(`UPDATE channels SET rot_minute=?, rot_item=?, rot_day=? WHERE id=?`, minute, item, day, channel)
	return err
}

func (d *DB) SetRotation(channel string, item, day int64) error {
	_, err := d.Exec(`UPDATE channels SET rot_item=?, rot_day=? WHERE id=?`, item, day, channel)
	return err
}
