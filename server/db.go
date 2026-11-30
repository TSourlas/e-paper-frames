package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS channels(
  id TEXT PRIMARY KEY, name TEXT NOT NULL,
  mode TEXT NOT NULL DEFAULT 'slideshow',   -- 'slideshow' or 'pin'
  pin_item INTEGER,
  quiet_start INTEGER, quiet_end INTEGER,   -- minutes after midnight, NULL = no quiet hours
  slides_anchor INTEGER NOT NULL DEFAULT 0  -- unix time the slideshow cycle counts from
);
CREATE TABLE IF NOT EXISTS frames(
  id TEXT PRIMARY KEY, name TEXT NOT NULL,
  token_hash BLOB NOT NULL,
  channel TEXT NOT NULL REFERENCES channels(id),
  fw_target TEXT,                            -- firmware version this frame should run, NULL = leave alone
  created INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS frame_status(
  frame TEXT PRIMARY KEY REFERENCES frames(id),
  last_seen INTEGER, last_report INTEGER, shown_hash TEXT, rssi INTEGER, fw TEXT,
  uptime_s INTEGER, free_heap INTEGER, free_psram INTEGER, last_error TEXT
);
CREATE TABLE IF NOT EXISTS items(
  id INTEGER PRIMARY KEY, kind TEXT NOT NULL, name TEXT NOT NULL, params TEXT NOT NULL,
  original TEXT, original_sha TEXT, created INTEGER NOT NULL, deleted INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS slides(
  channel TEXT NOT NULL, pos INTEGER NOT NULL, item INTEGER NOT NULL, duration_s INTEGER NOT NULL,
  PRIMARY KEY(channel, pos)
);
CREATE TABLE IF NOT EXISTS overrides(
  id INTEGER PRIMARY KEY, channel TEXT NOT NULL, item INTEGER NOT NULL,
  starts INTEGER NOT NULL, expires INTEGER NOT NULL, cancelled INTEGER NOT NULL DEFAULT 0, created INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS schedules(
  id INTEGER PRIMARY KEY, channel TEXT NOT NULL, item INTEGER NOT NULL,
  days INTEGER NOT NULL,                      -- bit 0 = Monday ... bit 6 = Sunday
  start_min INTEGER NOT NULL, end_min INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS renders(hash TEXT PRIMARY KEY, item INTEGER, sha256 TEXT NOT NULL, created INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS history(id INTEGER PRIMARY KEY, frame TEXT NOT NULL, hash TEXT NOT NULL, item INTEGER, at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS history_frame_at ON history(frame, at);
CREATE TABLE IF NOT EXISTS firmware(version TEXT PRIMARY KEY, sha256 TEXT NOT NULL, size INTEGER NOT NULL, created INTEGER NOT NULL, note TEXT);
`

type DB struct{ *sql.DB }

func OpenDB(path string) (*DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer; the load is tiny
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO channels(id, name) VALUES('main', 'Main')`); err != nil {
		return nil, err
	}
	d := &DB{db}
	if err := d.migrate(); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return d, nil
}

// migrate adds columns that later versions need. Additive only, so a rollback still works.
func (d *DB) migrate() error {
	cols := map[string]bool{}
	rows, err := d.Query(`PRAGMA table_info(frames)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk)
		cols[name] = true
	}
	rows.Close()
	for _, c := range []struct{ name, ddl string }{
		{"hw_id", `ALTER TABLE frames ADD COLUMN hw_id TEXT`},                               // the frame's MAC, set by enrolment
		{"status", `ALTER TABLE frames ADD COLUMN status TEXT NOT NULL DEFAULT 'active'`},   // active, pending, rejected
		{"requested", `ALTER TABLE frames ADD COLUMN requested INTEGER NOT NULL DEFAULT 0`}, // when it last asked to join
	} {
		if !cols[c.name] {
			if _, err := d.Exec(c.ddl); err != nil {
				return err
			}
		}
	}
	if _, err = d.Exec(`CREATE INDEX IF NOT EXISTS frames_hw ON frames(hw_id)`); err != nil {
		return err
	}
	// battery readings in frame_status
	scols := map[string]bool{}
	rows, err = d.Query(`PRAGMA table_info(frame_status)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk)
		scols[name] = true
	}
	rows.Close()
	for _, c := range []string{"battery_mv", "battery_pct"} {
		if !scols[c] {
			if _, err := d.Exec(`ALTER TABLE frame_status ADD COLUMN ` + c + ` INTEGER NOT NULL DEFAULT 0`); err != nil {
				return err
			}
		}
	}
	return d.migrateTelemetry()
}

func tokenHash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// ---------------------------------------------------------------- types

type Channel struct {
	ID, Name     string
	Mode         string
	PinItem      int64
	QuietStart   int // -1 = off
	QuietEnd     int
	SlidesAnchor int64
}

type Frame struct {
	ID, Name, Channel string
	TokenHash         []byte
	FwTarget          string
	HwID, Status      string
	Requested         int64
}

type Status struct {
	Frame      string `json:"-"`
	LastSeen   int64  `json:"-"`
	LastReport int64  `json:"-"`
	ShownHash  string `json:"shown_hash"`
	RSSI       int    `json:"rssi"`
	FW         string `json:"fw"`
	UptimeS    int64  `json:"uptime_s"`
	FreeHeap   int64  `json:"free_heap"`
	FreePSRAM  int64  `json:"free_psram"`
	LastError  string `json:"last_error"`
	BatteryMV  int    `json:"battery_mv"`  // 0 = no reading (older firmware)
	BatteryPct int    `json:"battery_pct"` // estimate from a LiPo discharge curve
	// battery-mode telemetry (firmware 0.6+)
	SSID        string `json:"ssid"`
	Channel     int    `json:"channel"`
	Charging    bool   `json:"charging"`
	Power       string `json:"power"` // "usb" or "battery"
	Wake        string `json:"wake"`  // timer, button, power-on
	AwakeMS     int64  `json:"awake_ms"`
	BootCount   int64  `json:"boot_count"`
	NextCheckAt int64  `json:"-"`       // what the server told the frame last time
	Display     string `json:"display"` // "ok", "not connected", "unknown" (firmware 0.6.1+)
}

type Item struct {
	ID          int64
	Kind        string // image, text, html
	Name        string
	Params      json.RawMessage
	Original    string // file name in originals/, for images
	OriginalSHA string
	Created     int64
}

type Slide struct {
	Pos       int
	Item      int64
	DurationS int
}

type Override struct {
	ID              int64
	Channel         string
	Frame           string // "" = every frame on the channel
	Item            int64
	Starts, Expires int64
}

type Schedule struct {
	ID               int64
	Channel          string
	Item             int64
	Days             int
	StartMin, EndMin int
}

// ---------------------------------------------------------------- channels

func (d *DB) Channel(id string) (Channel, error) {
	var c Channel
	var pin, qs, qe sql.NullInt64
	err := d.QueryRow(`SELECT id, name, mode, pin_item, quiet_start, quiet_end, slides_anchor FROM channels WHERE id=?`, id).
		Scan(&c.ID, &c.Name, &c.Mode, &pin, &qs, &qe, &c.SlidesAnchor)
	c.PinItem = pin.Int64
	c.QuietStart, c.QuietEnd = -1, -1
	if qs.Valid && qe.Valid {
		c.QuietStart, c.QuietEnd = int(qs.Int64), int(qe.Int64)
	}
	return c, err
}

func (d *DB) SetPin(channel string, item int64) error {
	_, err := d.Exec(`UPDATE channels SET mode='pin', pin_item=? WHERE id=?`, item, channel)
	return err
}

func (d *DB) SetSlideshowMode(channel string) error {
	_, err := d.Exec(`UPDATE channels SET mode='slideshow' WHERE id=?`, channel)
	return err
}

func (d *DB) SetQuiet(channel string, start, end int) error {
	var err error
	if start < 0 {
		_, err = d.Exec(`UPDATE channels SET quiet_start=NULL, quiet_end=NULL WHERE id=?`, channel)
	} else {
		_, err = d.Exec(`UPDATE channels SET quiet_start=?, quiet_end=? WHERE id=?`, start, end, channel)
	}
	return err
}

// ---------------------------------------------------------------- frames

func (d *DB) Frames() ([]Frame, error) {
	rows, err := d.Query(`SELECT id, name, channel, token_hash, COALESCE(fw_target,''), COALESCE(hw_id,''), status, requested FROM frames ORDER BY created`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Frame
	for rows.Next() {
		var f Frame
		if err := rows.Scan(&f.ID, &f.Name, &f.Channel, &f.TokenHash, &f.FwTarget, &f.HwID, &f.Status, &f.Requested); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (d *DB) UpsertFrame(id, name, token string) error {
	_, err := d.Exec(`INSERT INTO frames(id, name, token_hash, channel, created) VALUES(?,?,?,'main',?)
	  ON CONFLICT(id) DO UPDATE SET token_hash=excluded.token_hash, name=excluded.name`,
		id, name, tokenHash(token), time.Now().Unix())
	return err
}

// ---------------------------------------------------------------- enrolment

func (d *DB) FrameByHw(hw string) (*Frame, error) {
	frames, err := d.Frames()
	if err != nil {
		return nil, err
	}
	for i := range frames {
		if frames[i].HwID == hw {
			return &frames[i], nil
		}
	}
	return nil, nil
}

func (d *DB) CountPending() (n int) {
	d.QueryRow(`SELECT COUNT(*) FROM frames WHERE status='pending'`).Scan(&n)
	return
}

func (d *DB) FrameIDTaken(id string) bool {
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM frames WHERE id=?`, id).Scan(&n)
	return n > 0
}

func (d *DB) AddPendingFrame(id, name, hw, token string) error {
	now := time.Now().Unix()
	_, err := d.Exec(`INSERT INTO frames(id, name, token_hash, channel, created, hw_id, status, requested) VALUES(?,?,?,'main',?,?,'pending',?)`,
		id, name, tokenHash(token), now, hw, now)
	return err
}

// ReRegister: a known frame came back with a new token (its settings were wiped): it has to
// be accepted again.
func (d *DB) ReRegister(id, token string) error {
	_, err := d.Exec(`UPDATE frames SET token_hash=?, status='pending', requested=? WHERE id=?`, tokenHash(token), time.Now().Unix(), id)
	return err
}

// TouchRequest: a waiting frame asked again; it may bring a new name from its setup page.
func (d *DB) TouchRequest(id, name string) {
	d.Exec(`UPDATE frames SET requested=?, name=CASE WHEN ?<>'' THEN ? ELSE name END WHERE id=? AND status='pending'`,
		time.Now().Unix(), name, name, id)
}

// Accept makes a pending frame active. With as != "", the pending frame takes the place of
// an existing one (same id, history and settings; the new hardware's token and MAC).
func (d *DB) Accept(pending, as string) error {
	if as == "" || as == pending {
		_, err := d.Exec(`UPDATE frames SET status='active' WHERE id=? AND status='pending'`, pending)
		return err
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var tok []byte
	var hw string
	if err := tx.QueryRow(`SELECT token_hash, COALESCE(hw_id,'') FROM frames WHERE id=? AND status='pending'`, pending).Scan(&tok, &hw); err != nil {
		return fmt.Errorf("no pending frame %q", pending)
	}
	if _, err := tx.Exec(`DELETE FROM frame_status WHERE frame=?`, pending); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM frames WHERE id=?`, pending); err != nil {
		return err
	}
	r, err := tx.Exec(`UPDATE frames SET token_hash=?, hw_id=?, status='active' WHERE id=?`, tok, hw, as)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return fmt.Errorf("no frame %q to replace", as)
	}
	return tx.Commit()
}

func (d *DB) Reject(id string) error {
	_, err := d.Exec(`UPDATE frames SET status='rejected' WHERE id=?`, id)
	return err
}

func (d *DB) RenameFrame(id, name string) error {
	_, err := d.Exec(`UPDATE frames SET name=? WHERE id=?`, name, id)
	return err
}

// DeleteFrame forgets a frame; its history stays.
func (d *DB) DeleteFrame(id string) error {
	if _, err := d.Exec(`DELETE FROM frame_status WHERE frame=?`, id); err != nil {
		return err
	}
	_, err := d.Exec(`DELETE FROM frames WHERE id=?`, id)
	return err
}

func (d *DB) SetFwTarget(frame, version string) error {
	var v any = version
	if version == "" {
		v = nil
	}
	_, err := d.Exec(`UPDATE frames SET fw_target=? WHERE id=?`, v, frame)
	return err
}

func (d *DB) LoadStatuses() (map[string]*Status, error) {
	rows, err := d.Query(`SELECT frame, COALESCE(last_seen,0), COALESCE(last_report,0), COALESCE(shown_hash,''), COALESCE(rssi,0),
	  COALESCE(fw,''), COALESCE(uptime_s,0), COALESCE(free_heap,0), COALESCE(free_psram,0), COALESCE(last_error,''), battery_mv, battery_pct FROM frame_status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*Status{}
	for rows.Next() {
		s := &Status{}
		if err := rows.Scan(&s.Frame, &s.LastSeen, &s.LastReport, &s.ShownHash, &s.RSSI, &s.FW, &s.UptimeS, &s.FreeHeap, &s.FreePSRAM, &s.LastError, &s.BatteryMV, &s.BatteryPct); err != nil {
			return nil, err
		}
		out[s.Frame] = s
	}
	return out, rows.Err()
}

func (d *DB) SaveStatus(s *Status) error {
	_, err := d.Exec(`INSERT INTO frame_status(frame, last_seen, last_report, shown_hash, rssi, fw, uptime_s, free_heap, free_psram, last_error, battery_mv, battery_pct)
	  VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(frame) DO UPDATE SET last_seen=excluded.last_seen, last_report=excluded.last_report,
	  shown_hash=excluded.shown_hash, rssi=excluded.rssi, fw=excluded.fw, uptime_s=excluded.uptime_s, free_heap=excluded.free_heap,
	  free_psram=excluded.free_psram, last_error=excluded.last_error, battery_mv=excluded.battery_mv, battery_pct=excluded.battery_pct`,
		s.Frame, s.LastSeen, s.LastReport, s.ShownHash, s.RSSI, s.FW, s.UptimeS, s.FreeHeap, s.FreePSRAM, s.LastError, s.BatteryMV, s.BatteryPct)
	if err != nil {
		return err
	}
	return d.SaveStatusExtras(s)
}

// ---------------------------------------------------------------- items

func (d *DB) AddItem(it *Item) error {
	it.Created = time.Now().Unix()
	r, err := d.Exec(`INSERT INTO items(kind, name, params, original, original_sha, created) VALUES(?,?,?,?,?,?)`,
		it.Kind, it.Name, string(it.Params), it.Original, it.OriginalSHA, it.Created)
	if err != nil {
		return err
	}
	it.ID, err = r.LastInsertId()
	return err
}

func (d *DB) UpdateItem(id int64, name string, params json.RawMessage) error {
	_, err := d.Exec(`UPDATE items SET name=?, params=? WHERE id=?`, name, string(params), id)
	return err
}

func (d *DB) DeleteItem(id int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`UPDATE items SET deleted=1 WHERE id=?`,
		`DELETE FROM slides WHERE item=?`,
		`DELETE FROM schedules WHERE item=?`,
		`UPDATE overrides SET cancelled=1 WHERE item=?`,
		`UPDATE channels SET mode='slideshow', pin_item=NULL WHERE pin_item=?`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	if err := renumberSlides(tx, "main"); err != nil {
		return err
	}
	return tx.Commit()
}

func renumberSlides(tx *sql.Tx, channel string) error {
	rows, err := tx.Query(`SELECT pos FROM slides WHERE channel=? ORDER BY pos`, channel)
	if err != nil {
		return err
	}
	var ps []int
	for rows.Next() {
		var p int
		rows.Scan(&p)
		ps = append(ps, p)
	}
	rows.Close()
	for i, p := range ps {
		if _, err := tx.Exec(`UPDATE slides SET pos=? WHERE channel=? AND pos=?`, -1-i, channel, p); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`UPDATE slides SET pos=-pos-1 WHERE channel=?`, channel)
	return err
}

var errNotFound = errors.New("not found")

func (d *DB) Item(id int64) (*Item, error) {
	it := &Item{}
	var params string
	var orig, osha sql.NullString
	err := d.QueryRow(`SELECT id, kind, name, params, original, original_sha, created FROM items WHERE id=? AND deleted=0`, id).
		Scan(&it.ID, &it.Kind, &it.Name, &params, &orig, &osha, &it.Created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	it.Params, it.Original, it.OriginalSHA = json.RawMessage(params), orig.String, osha.String
	return it, err
}

func (d *DB) Items(kind string) ([]Item, error) {
	q := `SELECT id, kind, name, params, COALESCE(original,''), COALESCE(original_sha,''), created FROM items WHERE deleted=0`
	args := []any{}
	if kind != "" {
		q += ` AND kind=?`
		args = append(args, kind)
	}
	rows, err := d.Query(q+` ORDER BY id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Item
	for rows.Next() {
		var it Item
		var params string
		if err := rows.Scan(&it.ID, &it.Kind, &it.Name, &params, &it.Original, &it.OriginalSHA, &it.Created); err != nil {
			return nil, err
		}
		it.Params = json.RawMessage(params)
		out = append(out, it)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------- slideshow, overrides, schedules

func (d *DB) Slides(channel string) ([]Slide, error) {
	rows, err := d.Query(`SELECT s.pos, s.item, s.duration_s FROM slides s JOIN items i ON i.id=s.item AND i.deleted=0
	  WHERE s.channel=? ORDER BY s.pos`, channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Slide
	for rows.Next() {
		var s Slide
		if err := rows.Scan(&s.Pos, &s.Item, &s.DurationS); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SetSlides replaces the slideshow and restarts its cycle now, so the new first slide shows.
func (d *DB) SetSlides(channel string, slides []Slide) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM slides WHERE channel=?`, channel); err != nil {
		return err
	}
	for i, s := range slides {
		if _, err := tx.Exec(`INSERT INTO slides(channel, pos, item, duration_s) VALUES(?,?,?,?)`, channel, i, s.Item, s.DurationS); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE channels SET slides_anchor=? WHERE id=?`, time.Now().Unix(), channel); err != nil {
		return err
	}
	return tx.Commit()
}

// AddOverride shows item from now until `until`, on one frame or (frame "") on all of the channel.
func (d *DB) AddOverride(channel, frame string, item int64, now, until time.Time) error {
	_, err := d.Exec(`INSERT INTO overrides(channel, frame, item, starts, expires, created) VALUES(?,?,?,?,?,?)`,
		channel, frame, item, now.Unix(), until.Unix(), now.Unix())
	return err
}

// CancelOverride ends one override.
func (d *DB) CancelOverride(channel string, id int64) error {
	_, err := d.Exec(`UPDATE overrides SET cancelled=1 WHERE channel=? AND id=?`, channel, id)
	return err
}

// CancelFrameOverrides ends the overrides aimed at one frame; those for all frames stay.
func (d *DB) CancelFrameOverrides(channel, frame string) error {
	_, err := d.Exec(`UPDATE overrides SET cancelled=1 WHERE channel=? AND frame=? AND cancelled=0`, channel, frame)
	return err
}

// ActiveOverrides lists what is shown instead of the rotation right now, newest first.
func (d *DB) ActiveOverrides(channel string, now int64) ([]Override, error) {
	rows, err := d.Query(`SELECT id, channel, frame, item, starts, expires FROM overrides
	  WHERE channel=? AND cancelled=0 AND starts<=? AND expires>? ORDER BY created DESC, id DESC`, channel, now, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Override
	for rows.Next() {
		var o Override
		if err := rows.Scan(&o.ID, &o.Channel, &o.Frame, &o.Item, &o.Starts, &o.Expires); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (d *DB) CancelOverrides(channel string) error {
	_, err := d.Exec(`UPDATE overrides SET cancelled=1 WHERE channel=? AND cancelled=0`, channel)
	return err
}

// ActiveOverride: the newest override that applies to frame (or, for frame "", to the whole
// channel). An override for one frame and one for all frames: the newer one wins.
func (d *DB) ActiveOverride(channel, frame string, now int64) (*Override, error) {
	o := &Override{}
	err := d.QueryRow(`SELECT id, channel, frame, item, starts, expires FROM overrides
	  WHERE channel=? AND (frame='' OR frame=?) AND cancelled=0 AND starts<=? AND expires>?
	  ORDER BY created DESC, id DESC LIMIT 1`, channel, frame, now, now).
		Scan(&o.ID, &o.Channel, &o.Frame, &o.Item, &o.Starts, &o.Expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return o, err
}

func (d *DB) Schedules(channel string) ([]Schedule, error) {
	rows, err := d.Query(`SELECT id, channel, item, days, start_min, end_min FROM schedules WHERE channel=? ORDER BY start_min`, channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Schedule
	for rows.Next() {
		var s Schedule
		if err := rows.Scan(&s.ID, &s.Channel, &s.Item, &s.Days, &s.StartMin, &s.EndMin); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (d *DB) AddSchedule(s Schedule) error {
	_, err := d.Exec(`INSERT INTO schedules(channel, item, days, start_min, end_min) VALUES(?,?,?,?,?)`,
		s.Channel, s.Item, s.Days, s.StartMin, s.EndMin)
	return err
}

func (d *DB) DeleteSchedule(id int64) error {
	_, err := d.Exec(`DELETE FROM schedules WHERE id=?`, id)
	return err
}

// ---------------------------------------------------------------- renders, history, firmware

func (d *DB) RenderSHA(hash string) (string, int64, bool) {
	var sha string
	var item sql.NullInt64
	err := d.QueryRow(`SELECT sha256, item FROM renders WHERE hash=?`, hash).Scan(&sha, &item)
	return sha, item.Int64, err == nil
}

func (d *DB) SaveRender(hash string, item int64, sha string) error {
	_, err := d.Exec(`INSERT OR REPLACE INTO renders(hash, item, sha256, created) VALUES(?,?,?,?)`, hash, item, sha, time.Now().Unix())
	return err
}

func (d *DB) AddHistory(frame, hash string, item int64) error {
	_, err := d.Exec(`INSERT INTO history(frame, hash, item, at) VALUES(?,?,?,?)`, frame, hash, item, time.Now().Unix())
	return err
}

type HistoryRow struct {
	Frame, Hash string
	Item        int64
	ItemName    string
	At          int64
}

func (d *DB) History(limit int) ([]HistoryRow, error) {
	rows, err := d.Query(`SELECT h.frame, h.hash, COALESCE(h.item,0), COALESCE(i.name,''), h.at FROM history h
	  LEFT JOIN items i ON i.id=h.item ORDER BY h.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HistoryRow
	for rows.Next() {
		var r HistoryRow
		if err := rows.Scan(&r.Frame, &r.Hash, &r.Item, &r.ItemName, &r.At); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type Firmware struct {
	Version, SHA256, Note string
	Size, Created         int64
}

func (d *DB) Firmwares() ([]Firmware, error) {
	rows, err := d.Query(`SELECT version, sha256, size, created, COALESCE(note,'') FROM firmware ORDER BY created DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Firmware
	for rows.Next() {
		var f Firmware
		if err := rows.Scan(&f.Version, &f.SHA256, &f.Size, &f.Created, &f.Note); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (d *DB) FirmwareByVersion(v string) (*Firmware, error) {
	f := &Firmware{}
	err := d.QueryRow(`SELECT version, sha256, size, created, COALESCE(note,'') FROM firmware WHERE version=?`, v).
		Scan(&f.Version, &f.SHA256, &f.Size, &f.Created, &f.Note)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	return f, err
}

func (d *DB) AddFirmware(f Firmware) error {
	_, err := d.Exec(`INSERT OR REPLACE INTO firmware(version, sha256, size, created, note) VALUES(?,?,?,?,?)`,
		f.Version, f.SHA256, f.Size, time.Now().Unix(), f.Note)
	return err
}
