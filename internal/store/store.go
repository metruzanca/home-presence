// Package store is the SQLite persistence layer.
package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Store wraps a SQLite database.
type Store struct {
	db *sql.DB
	mu sync.Mutex
}

// Open opens (and migrates) the database at path.
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create db dir: %w", err)
		}
	}
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// A single connection avoids writer contention and keeps the Pi's memory
	// footprint predictable. Every query here is sub-millisecond.
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		return nil, err
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

const schema = `
CREATE TABLE IF NOT EXISTS people (
	id                   INTEGER PRIMARY KEY AUTOINCREMENT,
	name                 TEXT NOT NULL,
	slug                 TEXT NOT NULL UNIQUE,
	color                TEXT NOT NULL DEFAULT '#5b8def',
	created_at           INTEGER NOT NULL,
	cycle_mode           TEXT NOT NULL DEFAULT 'auto',
	cycle_weeks          INTEGER NOT NULL DEFAULT 1,
	cycle_anchor         INTEGER NOT NULL DEFAULT 0,
	detected_cycle_weeks INTEGER NOT NULL DEFAULT 1,
	detected_confidence  TEXT NOT NULL DEFAULT '',
	detected_at          INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS devices (
	mac          TEXT PRIMARY KEY,
	ip           TEXT NOT NULL DEFAULT '',
	hostname     TEXT NOT NULL DEFAULT '',
	name         TEXT NOT NULL DEFAULT '',
	vendor       TEXT NOT NULL DEFAULT '',
	ui_type      TEXT NOT NULL DEFAULT '',
	ui_model     TEXT NOT NULL DEFAULT '',
	kind         TEXT NOT NULL DEFAULT 'unknown',
	person_id    INTEGER REFERENCES people(id) ON DELETE SET NULL,
	first_seen   INTEGER NOT NULL DEFAULT 0,
	last_seen    INTEGER NOT NULL DEFAULT 0,
	last_active  INTEGER NOT NULL DEFAULT 0,
	online       INTEGER NOT NULL DEFAULT 0,
	online_since INTEGER,
	band         TEXT NOT NULL DEFAULT '',
	signal       INTEGER NOT NULL DEFAULT 0,
	link_rate    INTEGER NOT NULL DEFAULT 0,
	ignored      INTEGER NOT NULL DEFAULT 0,
	updated_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS devices_person ON devices(person_id);

CREATE TABLE IF NOT EXISTS device_intervals (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	mac      TEXT NOT NULL,
	online   INTEGER NOT NULL,
	start_ts INTEGER NOT NULL,
	end_ts   INTEGER
);
CREATE INDEX IF NOT EXISTS device_intervals_mac ON device_intervals(mac, start_ts);

CREATE TABLE IF NOT EXISTS person_intervals (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	person_id INTEGER NOT NULL,
	home      INTEGER NOT NULL,
	start_ts  INTEGER NOT NULL,
	end_ts    INTEGER
);
CREATE INDEX IF NOT EXISTS person_intervals_person ON person_intervals(person_id, start_ts);

CREATE TABLE IF NOT EXISTS day_markers (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	person_id INTEGER NOT NULL REFERENCES people(id) ON DELETE CASCADE,
	kind      TEXT NOT NULL,
	day       TEXT NOT NULL,
	note      TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS day_markers_unique ON day_markers(person_id, kind, day);

CREATE TABLE IF NOT EXISTS predictions (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	person_id   INTEGER NOT NULL,
	made_at     INTEGER NOT NULL,
	for_ts      INTEGER NOT NULL,
	low_ts      INTEGER NOT NULL DEFAULT 0,
	high_ts     INTEGER NOT NULL DEFAULT 0,
	confidence  TEXT NOT NULL DEFAULT '',
	basis       TEXT NOT NULL DEFAULT '',
	support     INTEGER NOT NULL DEFAULT 0,
	resolved_at INTEGER,
	error_s     INTEGER
);
CREATE INDEX IF NOT EXISTS predictions_person ON predictions(person_id, made_at);

CREATE TABLE IF NOT EXISTS poll_log (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	ts       INTEGER NOT NULL,
	ok       INTEGER NOT NULL,
	devices  INTEGER NOT NULL DEFAULT 0,
	stations INTEGER NOT NULL DEFAULT 0,
	err      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS poll_log_ts ON poll_log(ts);

CREATE TABLE IF NOT EXISTS kv (
	k TEXT PRIMARY KEY,
	v TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS events (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	event_key  TEXT NOT NULL UNIQUE,
	kind       TEXT NOT NULL,
	person_id  INTEGER,
	device_mac TEXT NOT NULL DEFAULT '',
	title      TEXT NOT NULL,
	body       TEXT NOT NULL,
	url        TEXT NOT NULL DEFAULT '',
	priority   TEXT NOT NULL DEFAULT 'default',
	early      INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	read_at    INTEGER,
	pushed_at  INTEGER
);
CREATE INDEX IF NOT EXISTS events_created ON events(created_at);
CREATE INDEX IF NOT EXISTS events_person ON events(person_id, created_at);
CREATE INDEX IF NOT EXISTS events_kind ON events(kind, created_at);
`

func (s *Store) migrate() error {
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	// Older versions stored every device the router knew about. The device
	// list should only contain devices this service has seen online. Assigned
	// devices are kept so an intentional assignment is never lost.
	if _, err := s.db.Exec(`DELETE FROM devices
		WHERE last_seen = 0 AND online = 0 AND person_id IS NULL`); err != nil {
		return fmt.Errorf("prune unseen devices: %w", err)
	}
	// Older versions called the event log "notifications". Keep the rows when
	// upgrading, then retire the old table.
	if err := s.migrateEventTable(); err != nil {
		return err
	}
	personColumns := []string{
		`ALTER TABLE people ADD COLUMN cycle_mode TEXT NOT NULL DEFAULT 'auto'`,
		`ALTER TABLE people ADD COLUMN cycle_weeks INTEGER NOT NULL DEFAULT 1`,
		`ALTER TABLE people ADD COLUMN cycle_anchor INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE people ADD COLUMN detected_cycle_weeks INTEGER NOT NULL DEFAULT 1`,
		`ALTER TABLE people ADD COLUMN detected_confidence TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE people ADD COLUMN detected_at INTEGER NOT NULL DEFAULT 0`,
	}
	for _, stmt := range personColumns {
		if _, err := s.db.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			return fmt.Errorf("add people cycle column: %w", err)
		}
	}
	return nil
}

func (s *Store) migrateEventTable() error {
	var exists int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='notifications'`).Scan(&exists); err != nil {
		return fmt.Errorf("check notifications table: %w", err)
	}
	if exists == 0 {
		return nil
	}
	// Very old tables did not have the delivery marker.
	if _, err := s.db.Exec(`ALTER TABLE notifications ADD COLUMN pushed_at INTEGER`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column name") {
		return fmt.Errorf("add notifications.pushed_at: %w", err)
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO events
		(event_key, kind, person_id, device_mac, title, body, url, priority, early, created_at, read_at, pushed_at)
		SELECT event_key, kind, person_id, device_mac, title, body, url, priority, early, created_at, read_at,
			COALESCE(pushed_at, created_at)
		FROM notifications`); err != nil {
		return fmt.Errorf("copy notifications to events: %w", err)
	}
	if _, err := s.db.Exec(`DROP TABLE notifications`); err != nil {
		return fmt.Errorf("drop notifications: %w", err)
	}
	return nil
}

// Device is a known network device.
type Device struct {
	MAC         string
	IP          string
	Hostname    string
	Name        string
	Vendor      string
	UIType      string
	UIModel     string
	Kind        string
	PersonID    *int64
	FirstSeen   time.Time
	LastSeen    time.Time
	LastActive  time.Time
	Online      bool
	OnlineSince *time.Time
	Band        string
	Signal      int
	LinkRate    int
	Ignored     bool
}

// PresenceKind is the only device kind that decides home/away. Phones travel
// with people; laptops and other devices can stay associated while asleep.
const PresenceKind = "phone"

// CountsForPresence reports whether the device is used to decide presence.
func (d Device) CountsForPresence() bool {
	return d.PersonID != nil && d.Kind == PresenceKind && !d.Ignored
}

// DisplayName prefers a meaningful router name, then the hostname, then MAC.
func (d Device) DisplayName() string {
	name := strings.TrimSpace(d.Name)
	host := strings.TrimSpace(d.Hostname)
	if name != "" && !strings.HasPrefix(name, "unknown_") {
		return name
	}
	if host != "" && !strings.HasPrefix(host, "unknown_") {
		return host
	}
	if name != "" {
		return name
	}
	if host != "" {
		return host
	}
	return d.MAC
}

// Person is a tracked human.
type Person struct {
	ID                 int64     `json:"id"`
	Name               string    `json:"name"`
	Slug               string    `json:"slug"`
	Color              string    `json:"color"`
	CreatedAt          time.Time `json:"created_at"`
	CycleMode          string    `json:"cycle_mode"`
	CycleWeeks         int       `json:"cycle_weeks"`
	CycleAnchor        time.Time `json:"cycle_anchor,omitempty"`
	DetectedCycleWeeks int       `json:"detected_cycle_weeks"`
	DetectedConfidence string    `json:"detected_confidence,omitempty"`
	DetectedAt         time.Time `json:"detected_at,omitempty"`
}

// Day marker kinds. A scheduled marker repeats every cycle, while a one-off
// marker applies to a single local date.
const (
	DayMarkerScheduled = "scheduled"
	DayMarkerOneOff    = "oneoff"
)

// DayMarker excludes a day from routine training and forecasts.
type DayMarker struct {
	ID        int64     `json:"id"`
	PersonID  int64     `json:"person_id"`
	Kind      string    `json:"kind"`
	Day       string    `json:"day"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ValidDayMarkerKind reports whether kind is a supported marker.
func ValidDayMarkerKind(kind string) bool {
	return kind == DayMarkerScheduled || kind == DayMarkerOneOff
}

// Interval is one contiguous state span.
type Interval struct {
	Start time.Time
	End   time.Time // zero while open
	State bool      // true = home / online
}

// DeviceMeta is the non-state metadata refreshed on every poll.
type DeviceMeta struct {
	MAC        string
	IP         string
	Hostname   string
	Name       string
	Vendor     string
	UIType     string
	UIModel    string
	Band       string
	Signal     int
	LinkRate   int
	FirstSeen  time.Time
	LastActive time.Time
}

func toUnix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func fromUnix(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(v, 0)
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

// UpsertDevice writes metadata without touching presence state.
func (s *Store) UpsertDevice(m DeviceMeta, now time.Time) error {
	_, err := s.db.Exec(`
		INSERT INTO devices (mac, ip, hostname, name, vendor, ui_type, ui_model,
			first_seen, last_active, band, signal, link_rate, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(mac) DO UPDATE SET
			ip = excluded.ip, hostname = excluded.hostname, name = excluded.name,
			vendor = excluded.vendor, ui_type = excluded.ui_type, ui_model = excluded.ui_model,
			first_seen = CASE WHEN devices.first_seen = 0 THEN excluded.first_seen ELSE devices.first_seen END,
			last_active = excluded.last_active,
			band = excluded.band, signal = excluded.signal, link_rate = excluded.link_rate,
			updated_at = excluded.updated_at`,
		m.MAC, m.IP, m.Hostname, m.Name, m.Vendor, m.UIType, m.UIModel,
		toUnix(m.FirstSeen), toUnix(m.LastActive), m.Band, m.Signal, m.LinkRate, now.Unix())
	return err
}

// UpdateDeviceState advances one device's presence and records transitions.
// Offline transitions use the last time the device was seen, so the recorded
// departure is not inflated by the grace period.
func (s *Store) UpdateDeviceState(mac string, online bool, now time.Time, grace time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var cur int
	var lastSeen int64
	err = tx.QueryRow(`SELECT online, last_seen FROM devices WHERE mac = ?`, mac).Scan(&cur, &lastSeen)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	changed := false
	switch {
	case online:
		if cur == 0 {
			if err := closeInterval(tx, "device_intervals", "mac", mac, now); err != nil {
				return false, err
			}
			if _, err := tx.Exec(`INSERT INTO device_intervals (mac, online, start_ts) VALUES (?,1,?)`, mac, now.Unix()); err != nil {
				return false, err
			}
			if _, err := tx.Exec(`UPDATE devices SET online = 1, online_since = ?, last_seen = ?, updated_at = ? WHERE mac = ?`,
				now.Unix(), now.Unix(), now.Unix(), mac); err != nil {
				return false, err
			}
			changed = true
		} else if _, err := tx.Exec(`UPDATE devices SET last_seen = ?, updated_at = ? WHERE mac = ?`, now.Unix(), now.Unix(), mac); err != nil {
			return false, err
		}
	case cur == 1:
		seen := fromUnix(lastSeen)
		if !seen.IsZero() && now.Sub(seen) >= grace {
			if err := closeInterval(tx, "device_intervals", "mac", mac, seen); err != nil {
				return false, err
			}
			if _, err := tx.Exec(`INSERT INTO device_intervals (mac, online, start_ts) VALUES (?,0,?)`, mac, seen.Unix()); err != nil {
				return false, err
			}
			if _, err := tx.Exec(`UPDATE devices SET online = 0, online_since = NULL, updated_at = ? WHERE mac = ?`, now.Unix(), mac); err != nil {
				return false, err
			}
			changed = true
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return changed, nil
}

func closeInterval(tx *sql.Tx, table, keyCol, key string, end time.Time) error {
	_, err := tx.Exec(`UPDATE `+table+` SET end_ts = ? WHERE `+keyCol+` = ? AND end_ts IS NULL`, end.Unix(), key)
	return err
}

// UpdatePersonState recomputes a person's presence from their presence phones
// and records a transition when it changes. home is the resolved state.
func (s *Store) UpdatePersonState(personID int64, now time.Time) (changed bool, home bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback()

	var assigned, online int
	if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(SUM(online),0) FROM devices
		WHERE person_id = ? AND kind = ? AND ignored = 0`, personID, PresenceKind).Scan(&assigned, &online); err != nil {
		return false, false, err
	}
	if assigned == 0 {
		// No presence phone means no opinion: close any open interval but do
		// not invent an away state.
		if err := closeInterval(tx, "person_intervals", "person_id", fmt.Sprint(personID), now); err != nil {
			return false, false, err
		}
		return false, false, tx.Commit()
	}

	home = online > 0
	start := now
	if !home {
		// Departures are detected grace seconds after they happen. Anchor the
		// away span at the last time any presence device was seen so the
		// recorded departure is not biased by the grace period.
		var lastSeen sql.NullInt64
		if err := tx.QueryRow(`SELECT MAX(last_seen) FROM devices
			WHERE person_id = ? AND kind = ? AND ignored = 0`, personID, PresenceKind).Scan(&lastSeen); err != nil {
			return false, home, err
		}
		if lastSeen.Valid && lastSeen.Int64 > 0 {
			t := time.Unix(lastSeen.Int64, 0)
			if t.Before(now) && t.After(now.Add(-24*time.Hour)) {
				start = t
			}
		}
	}

	var cur int
	var openID int64
	err = tx.QueryRow(`SELECT id, home FROM person_intervals WHERE person_id = ? AND end_ts IS NULL`, personID).Scan(&openID, &cur)
	if err == sql.ErrNoRows {
		if _, err := tx.Exec(`INSERT INTO person_intervals (person_id, home, start_ts) VALUES (?,?,?)`, personID, boolInt(home), start.Unix()); err != nil {
			return false, home, err
		}
		return true, home, tx.Commit()
	}
	if err != nil {
		return false, home, err
	}
	if boolInt(home) == cur {
		return false, home, tx.Commit()
	}
	if _, err := tx.Exec(`UPDATE person_intervals SET end_ts = ? WHERE id = ?`, start.Unix(), openID); err != nil {
		return false, home, err
	}
	if _, err := tx.Exec(`INSERT INTO person_intervals (person_id, home, start_ts) VALUES (?,?,?)`, personID, boolInt(home), start.Unix()); err != nil {
		return false, home, err
	}
	return true, home, tx.Commit()
}

// InsertPersonIntervals bulk-inserts intervals, used by the dev seeder.
func (s *Store) InsertPersonIntervals(personID int64, ivs []Interval) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, iv := range ivs {
		if _, err := tx.Exec(`INSERT INTO person_intervals (person_id, home, start_ts, end_ts) VALUES (?,?,?,?)`,
			personID, boolInt(iv.State), iv.Start.Unix(), nullTime(iv.End)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// InsertDeviceIntervals bulk-inserts intervals, used by the dev seeder.
func (s *Store) InsertDeviceIntervals(mac string, ivs []Interval) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, iv := range ivs {
		if _, err := tx.Exec(`INSERT INTO device_intervals (mac, online, start_ts, end_ts) VALUES (?,?,?,?)`,
			mac, boolInt(iv.State), iv.Start.Unix(), nullTime(iv.End)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Devices returns every device ordered by owner then name.
func (s *Store) Devices() ([]Device, error) {
	rows, err := s.db.Query(`SELECT mac, ip, hostname, name, vendor, ui_type, ui_model, kind,
		person_id, first_seen, last_seen, last_active, online, online_since, band, signal, link_rate, ignored
		FROM devices ORDER BY person_id IS NULL, person_id, name, mac`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		var d Device
		var firstSeen, lastSeen, lastActive int64
		var online, ignored int
		var since sql.NullInt64
		var person sql.NullInt64
		if err := rows.Scan(&d.MAC, &d.IP, &d.Hostname, &d.Name, &d.Vendor, &d.UIType, &d.UIModel,
			&d.Kind, &person, &firstSeen, &lastSeen, &lastActive, &online, &since,
			&d.Band, &d.Signal, &d.LinkRate, &ignored); err != nil {
			return nil, err
		}
		d.PersonID = nullInt64Ptr(person)
		d.FirstSeen = fromUnix(firstSeen)
		d.LastSeen = fromUnix(lastSeen)
		d.LastActive = fromUnix(lastActive)
		d.Online = online == 1
		d.Ignored = ignored == 1
		if since.Valid {
			t := time.Unix(since.Int64, 0)
			d.OnlineSince = &t
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// MarkDeviceSeen records that the service has seen a device online without
// changing its current state. Used by the demo seeder.
func (s *Store) MarkDeviceSeen(mac string, at time.Time) error {
	_, err := s.db.Exec(`UPDATE devices SET last_seen = ? WHERE mac = ?`, at.Unix(), mac)
	return err
}

// DeviceExists reports whether this service has stored a device.
func (s *Store) DeviceExists(mac string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM devices WHERE mac = ?`, mac).Scan(&n)
	return n > 0, err
}

// Device returns one device by MAC.
func (s *Store) Device(mac string) (*Device, error) {
	all, err := s.Devices()
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].MAC == mac {
			return &all[i], nil
		}
	}
	return nil, sql.ErrNoRows
}

// SetDeviceOwner assigns a device to a person and sets its kind.
func (s *Store) SetDeviceOwner(mac string, personID *int64, kind string, ignored bool) error {
	_, err := s.db.Exec(`UPDATE devices SET person_id = ?, kind = ?, ignored = ?, updated_at = ? WHERE mac = ?`,
		personID, kind, boolInt(ignored), time.Now().Unix(), mac)
	return err
}

func nullInt64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

// People returns all people.
func (s *Store) People() ([]Person, error) {
	rows, err := s.db.Query(`SELECT id, name, slug, color, created_at,
		cycle_mode, cycle_weeks, cycle_anchor, detected_cycle_weeks, detected_confidence, detected_at
		FROM people ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Person
	for rows.Next() {
		var p Person
		var created, anchor, detectedAt int64
		if err := rows.Scan(&p.ID, &p.Name, &p.Slug, &p.Color, &created,
			&p.CycleMode, &p.CycleWeeks, &anchor, &p.DetectedCycleWeeks, &p.DetectedConfidence, &detectedAt); err != nil {
			return nil, err
		}
		p.CreatedAt = fromUnix(created)
		p.CycleAnchor = fromUnix(anchor)
		p.DetectedAt = fromUnix(detectedAt)
		out = append(out, p)
	}
	return out, rows.Err()
}

// CreatePerson inserts a person.
func (s *Store) CreatePerson(name, slug, color string) (*Person, error) {
	now := time.Now()
	res, err := s.db.Exec(`INSERT INTO people (name, slug, color, created_at) VALUES (?,?,?,?)`,
		name, slug, color, now.Unix())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &Person{
		ID: id, Name: name, Slug: slug, Color: color, CreatedAt: now,
		CycleMode: "auto", CycleWeeks: 1, DetectedCycleWeeks: 1,
	}, nil
}

// UpdatePersonCycle sets the per-person cycle preference.
func (s *Store) UpdatePersonCycle(id int64, mode string, weeks int, anchor time.Time) error {
	if mode != "auto" && mode != "off" && mode != "manual" {
		mode = "auto"
	}
	if weeks < 1 || weeks > 4 {
		weeks = 1
	}
	_, err := s.db.Exec(`UPDATE people SET cycle_mode = ?, cycle_weeks = ?, cycle_anchor = ? WHERE id = ?`,
		mode, weeks, toUnix(anchor), id)
	return err
}

// SetDetectedCycle records the latest automatic cycle detection.
func (s *Store) SetDetectedCycle(id int64, weeks int, confidence string, at time.Time) error {
	_, err := s.db.Exec(`UPDATE people SET detected_cycle_weeks = ?, detected_confidence = ?, detected_at = ? WHERE id = ?`,
		weeks, confidence, at.Unix(), id)
	return err
}

// DayMarkers returns a person's day markers ordered by date.
func (s *Store) DayMarkers(personID int64) ([]DayMarker, error) {
	rows, err := s.db.Query(`SELECT id, person_id, kind, day, note, created_at
		FROM day_markers WHERE person_id = ? ORDER BY day, id`, personID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DayMarker
	for rows.Next() {
		var m DayMarker
		var created int64
		if err := rows.Scan(&m.ID, &m.PersonID, &m.Kind, &m.Day, &m.Note, &created); err != nil {
			return nil, err
		}
		m.CreatedAt = fromUnix(created)
		out = append(out, m)
	}
	return out, rows.Err()
}

// AddDayMarker inserts or updates a marker for one person and local date.
func (s *Store) AddDayMarker(personID int64, kind, day, note string) (*DayMarker, error) {
	if !ValidDayMarkerKind(kind) {
		return nil, fmt.Errorf("invalid day marker kind %q", kind)
	}
	parsed, err := time.Parse("2006-01-02", day)
	if err != nil {
		return nil, fmt.Errorf("invalid day marker date %q: %w", day, err)
	}
	day = parsed.Format("2006-01-02")
	note = strings.TrimSpace(note)
	now := time.Now()
	if _, err := s.db.Exec(`INSERT INTO day_markers (person_id, kind, day, note, created_at)
		VALUES (?,?,?,?,?)
		ON CONFLICT(person_id, kind, day) DO UPDATE SET note = excluded.note`,
		personID, kind, day, note, now.Unix()); err != nil {
		return nil, err
	}
	var m DayMarker
	var created int64
	if err := s.db.QueryRow(`SELECT id, person_id, kind, day, note, created_at
		FROM day_markers WHERE person_id = ? AND kind = ? AND day = ?`,
		personID, kind, day).Scan(&m.ID, &m.PersonID, &m.Kind, &m.Day, &m.Note, &created); err != nil {
		return nil, err
	}
	m.CreatedAt = fromUnix(created)
	return &m, nil
}

// DeleteDayMarker removes one marker owned by a person.
func (s *Store) DeleteDayMarker(personID, id int64) error {
	_, err := s.db.Exec(`DELETE FROM day_markers WHERE id = ? AND person_id = ?`, id, personID)
	return err
}

// DeletePerson removes a person and unassigns their devices.
func (s *Store) DeletePerson(id int64) error {
	if _, err := s.db.Exec(`UPDATE devices SET person_id = NULL WHERE person_id = ?`, id); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM people WHERE id = ?`, id)
	return err
}

// PersonIntervals returns intervals overlapping [from, to].
func (s *Store) PersonIntervals(personID int64, from, to time.Time) ([]Interval, error) {
	rows, err := s.db.Query(`SELECT start_ts, end_ts, home FROM person_intervals
		WHERE person_id = ? AND (end_ts IS NULL OR end_ts >= ?) AND start_ts <= ?
		ORDER BY start_ts`, personID, from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanIntervals(rows)
}

// AllPersonIntervals returns intervals for every person in the window.
func (s *Store) AllPersonIntervals(from, to time.Time) (map[int64][]Interval, error) {
	rows, err := s.db.Query(`SELECT person_id, start_ts, end_ts, home FROM person_intervals
		WHERE (end_ts IS NULL OR end_ts >= ?) AND start_ts <= ? ORDER BY person_id, start_ts`,
		from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64][]Interval)
	for rows.Next() {
		var pid, start int64
		var end sql.NullInt64
		var home int
		if err := rows.Scan(&pid, &start, &end, &home); err != nil {
			return nil, err
		}
		iv := Interval{Start: time.Unix(start, 0), State: home == 1}
		if end.Valid {
			iv.End = time.Unix(end.Int64, 0)
		}
		out[pid] = append(out[pid], iv)
	}
	return out, rows.Err()
}

func scanIntervals(rows *sql.Rows) ([]Interval, error) {
	var out []Interval
	for rows.Next() {
		var start int64
		var end sql.NullInt64
		var state int
		if err := rows.Scan(&start, &end, &state); err != nil {
			return nil, err
		}
		iv := Interval{Start: time.Unix(start, 0), State: state == 1}
		if end.Valid {
			iv.End = time.Unix(end.Int64, 0)
		}
		out = append(out, iv)
	}
	return out, rows.Err()
}

// KVGet reads a key from the kv table.
func (s *Store) KVGet(key string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT v FROM kv WHERE k = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

// KVSet writes a key to the kv table.
func (s *Store) KVSet(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO kv (k, v) VALUES (?,?) ON CONFLICT(k) DO UPDATE SET v = excluded.v`, key, value)
	return err
}

// Prediction is a stored return estimate, kept so accuracy can be measured.
type Prediction struct {
	ID         int64      `json:"id"`
	PersonID   int64      `json:"person_id"`
	MadeAt     time.Time  `json:"made_at"`
	ForAt      time.Time  `json:"for_at"`
	LowAt      time.Time  `json:"low_at"`
	HighAt     time.Time  `json:"high_at"`
	Confidence string     `json:"confidence"`
	Basis      string     `json:"basis"`
	Support    int        `json:"support"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
	ErrorS     *int64     `json:"error_s,omitempty"`
}

// SavePrediction stores a prediction.
func (s *Store) SavePrediction(p Prediction) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO predictions
		(person_id, made_at, for_ts, low_ts, high_ts, confidence, basis, support)
		VALUES (?,?,?,?,?,?,?,?)`,
		p.PersonID, p.MadeAt.Unix(), p.ForAt.Unix(), toUnix(p.LowAt), toUnix(p.HighAt),
		p.Confidence, p.Basis, p.Support)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ResolvePrediction scores the newest open prediction against the actual return.
func (s *Store) ResolvePrediction(personID int64, actual time.Time) error {
	var id, forTS int64
	err := s.db.QueryRow(`SELECT id, for_ts FROM predictions
		WHERE person_id = ? AND resolved_at IS NULL ORDER BY made_at DESC LIMIT 1`, personID).Scan(&id, &forTS)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE predictions SET resolved_at = ?, error_s = ? WHERE id = ?`,
		actual.Unix(), actual.Unix()-forTS, id)
	return err
}

// RecentPredictions returns the newest predictions for a person.
func (s *Store) RecentPredictions(personID int64, limit int) ([]Prediction, error) {
	rows, err := s.db.Query(`SELECT id, person_id, made_at, for_ts, low_ts, high_ts, confidence, basis, support, resolved_at, error_s
		FROM predictions WHERE person_id = ? ORDER BY made_at DESC LIMIT ?`, personID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Prediction
	for rows.Next() {
		var p Prediction
		var made, forTS, low, high int64
		var resolved sql.NullInt64
		var errS sql.NullInt64
		if err := rows.Scan(&p.ID, &p.PersonID, &made, &forTS, &low, &high, &p.Confidence,
			&p.Basis, &p.Support, &resolved, &errS); err != nil {
			return nil, err
		}
		p.MadeAt = time.Unix(made, 0)
		p.ForAt = fromUnix(forTS)
		p.LowAt = fromUnix(low)
		p.HighAt = fromUnix(high)
		if resolved.Valid {
			t := time.Unix(resolved.Int64, 0)
			p.ResolvedAt = &t
		}
		if errS.Valid {
			v := errS.Int64
			p.ErrorS = &v
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// LogPoll records the outcome of one router poll.
func (s *Store) LogPoll(at time.Time, ok bool, devices, stations int, errMsg string) error {
	_, err := s.db.Exec(`INSERT INTO poll_log (ts, ok, devices, stations, err) VALUES (?,?,?,?,?)`,
		at.Unix(), boolInt(ok), devices, stations, errMsg)
	// Keep the log small; it is only used for the health page.
	_, _ = s.db.Exec(`DELETE FROM poll_log WHERE ts < ?`, at.Add(-7*24*time.Hour).Unix())
	return err
}

// LastPoll returns the most recent poll entry.
type PollStatus struct {
	At       time.Time
	OK       bool
	Devices  int
	Stations int
	Err      string
}

// LastPoll returns the newest poll_log row.
func (s *Store) LastPoll() (PollStatus, error) {
	var p PollStatus
	var ts int64
	var ok int
	err := s.db.QueryRow(`SELECT ts, ok, devices, stations, err FROM poll_log ORDER BY id DESC LIMIT 1`).
		Scan(&ts, &ok, &p.Devices, &p.Stations, &p.Err)
	if err == sql.ErrNoRows {
		return p, nil
	}
	p.At = fromUnix(ts)
	p.OK = ok == 1
	return p, err
}

// Event is one row in the household event log.
type Event struct {
	ID         int64      `json:"id"`
	EventKey   string     `json:"-"`
	Kind       string     `json:"kind"`
	PersonID   *int64     `json:"person_id,omitempty"`
	PersonName string     `json:"person_name,omitempty"`
	DeviceMAC  string     `json:"device_mac,omitempty"`
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	URL        string     `json:"url,omitempty"`
	Priority   string     `json:"priority"`
	Early      bool       `json:"early"`
	CreatedAt  time.Time  `json:"created_at"`
	ReadAt     *time.Time `json:"read_at,omitempty"`
	PushedAt   *time.Time `json:"-"`
}

// EventQuery filters the event log.
type EventQuery struct {
	Limit      int
	BeforeID   int64
	PersonID   *int64
	Kind       string // exact kind, or "prediction" for return_soon and late
	UnreadOnly bool
}

// AddEvent inserts an event unless its key already exists. It returns true
// when a new row was written.
func (s *Store) AddEvent(e Event) (bool, error) {
	if e.EventKey == "" {
		return false, fmt.Errorf("event key is empty")
	}
	if e.Priority == "" {
		e.Priority = "default"
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now()
	}
	var pid any
	if e.PersonID != nil {
		pid = *e.PersonID
	}
	var read, pushed any
	if e.ReadAt != nil {
		read = e.ReadAt.Unix()
	}
	if e.PushedAt != nil {
		pushed = e.PushedAt.Unix()
	}
	res, err := s.db.Exec(`INSERT OR IGNORE INTO events
		(event_key, kind, person_id, device_mac, title, body, url, priority, early, created_at, read_at, pushed_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.EventKey, e.Kind, pid, e.DeviceMAC, e.Title, e.Body, e.URL, e.Priority,
		boolInt(e.Early), e.CreatedAt.Unix(), read, pushed)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	return rows > 0, err
}

// Events returns the newest events matching q.
func (s *Store) Events(q EventQuery) ([]Event, error) {
	if q.Limit <= 0 || q.Limit > 500 {
		q.Limit = 100
	}
	var where []string
	var args []any
	if q.BeforeID > 0 {
		where = append(where, "e.id < ?")
		args = append(args, q.BeforeID)
	}
	if q.PersonID != nil {
		where = append(where, "e.person_id = ?")
		args = append(args, *q.PersonID)
	}
	switch q.Kind {
	case "":
	case "prediction":
		where = append(where, "e.kind IN ('return_soon','late')")
	default:
		where = append(where, "e.kind = ?")
		args = append(args, q.Kind)
	}
	if q.UnreadOnly {
		where = append(where, "e.read_at IS NULL")
	}
	query := `SELECT e.id, e.event_key, e.kind, e.person_id, COALESCE(p.name,''),
		e.device_mac, e.title, e.body, e.url, e.priority, e.early, e.created_at, e.read_at
		FROM events e LEFT JOIN people p ON p.id = e.person_id`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY e.id DESC LIMIT ?"
	args = append(args, q.Limit)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var person, read sql.NullInt64
		var early int
		var created int64
		if err := rows.Scan(&e.ID, &e.EventKey, &e.Kind, &person, &e.PersonName,
			&e.DeviceMAC, &e.Title, &e.Body, &e.URL, &e.Priority, &early, &created, &read); err != nil {
			return nil, err
		}
		e.PersonID = nullInt64Ptr(person)
		e.Early = early == 1
		e.CreatedAt = time.Unix(created, 0)
		if read.Valid {
			t := time.Unix(read.Int64, 0)
			e.ReadAt = &t
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// PendingEvents returns events that still need external delivery. Early rows
// are optional.
func (s *Store) PendingEvents(limit int, includeEarly bool) ([]Event, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT e.id, e.event_key, e.kind, e.person_id, COALESCE(p.name,''),
		e.device_mac, e.title, e.body, e.url, e.priority, e.early, e.created_at, e.read_at, e.pushed_at
		FROM events e LEFT JOIN people p ON p.id = e.person_id
		WHERE e.pushed_at IS NULL`
	if !includeEarly {
		q += ` AND e.early = 0`
	}
	q += ` ORDER BY e.id LIMIT ?`
	rows, err := s.db.Query(q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var person, read, pushed sql.NullInt64
		var early int
		var created int64
		if err := rows.Scan(&e.ID, &e.EventKey, &e.Kind, &person, &e.PersonName,
			&e.DeviceMAC, &e.Title, &e.Body, &e.URL, &e.Priority, &early, &created, &read, &pushed); err != nil {
			return nil, err
		}
		e.PersonID = nullInt64Ptr(person)
		e.Early = early == 1
		e.CreatedAt = time.Unix(created, 0)
		if read.Valid {
			t := time.Unix(read.Int64, 0)
			e.ReadAt = &t
		}
		if pushed.Valid {
			t := time.Unix(pushed.Int64, 0)
			e.PushedAt = &t
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// MarkEventPushed records a successful external delivery.
func (s *Store) MarkEventPushed(id int64, at time.Time) error {
	_, err := s.db.Exec(`UPDATE events SET pushed_at = ? WHERE id = ?`, at.Unix(), id)
	return err
}

// EventUnreadCount returns the number of unread events.
func (s *Store) EventUnreadCount() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM events WHERE read_at IS NULL`).Scan(&n)
	return n, err
}

// MarkEventRead marks one event as read.
func (s *Store) MarkEventRead(id int64, at time.Time) error {
	_, err := s.db.Exec(`UPDATE events SET read_at = ? WHERE id = ? AND read_at IS NULL`, at.Unix(), id)
	return err
}

// MarkAllEventsRead marks every event as read.
func (s *Store) MarkAllEventsRead(at time.Time) error {
	_, err := s.db.Exec(`UPDATE events SET read_at = ? WHERE read_at IS NULL`, at.Unix())
	return err
}

// BackfillEvents reconstructs the event log from presence intervals and device
// first-seen times. It is safe to run on every start because event keys dedupe.
func (s *Store) BackfillEvents(loc *time.Location) error {
	if loc == nil {
		loc = time.UTC
	}
	var start int64
	if err := s.db.QueryRow(`SELECT COALESCE(MIN(start_ts),0) FROM person_intervals`).Scan(&start); err != nil {
		return err
	}
	if start <= 0 {
		return nil
	}
	people, err := s.People()
	if err != nil {
		return err
	}
	names := make(map[int64]string, len(people))
	for _, p := range people {
		names[p.ID] = p.Name
	}
	type intervalRow struct {
		personID int64
		home     int
		start    int64
	}
	rows, err := s.db.Query(`SELECT person_id, home, start_ts FROM person_intervals ORDER BY start_ts`)
	if err != nil {
		return err
	}
	var intervals []intervalRow
	for rows.Next() {
		var row intervalRow
		if err := rows.Scan(&row.personID, &row.home, &row.start); err != nil {
			rows.Close()
			return err
		}
		intervals = append(intervals, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, row := range intervals {
		name := names[row.personID]
		if name == "" {
			continue
		}
		at := time.Unix(row.start, 0).In(loc)
		kind, prefix, verb, body := "arrived", "arrive", "arrived", "Home at "+at.Format("15:04")+"."
		if row.home == 0 {
			kind, prefix, verb, body = "left", "leave", "left", "Left at "+at.Format("15:04")+"."
		}
		personID := row.personID
		if _, err := s.AddEvent(Event{
			EventKey: fmt.Sprintf("%s:%d:%d", prefix, row.personID, row.start),
			Kind:     kind, PersonID: &personID,
			Title: name + " " + verb, Body: body,
			URL: fmt.Sprintf("/person/%d", row.personID), CreatedAt: at,
			ReadAt: &at, PushedAt: &at,
		}); err != nil {
			return err
		}
	}

	devices, err := s.Devices()
	if err != nil {
		return err
	}
	now := time.Now()
	for _, d := range devices {
		if d.FirstSeen.IsZero() || d.FirstSeen.Unix() < start || d.FirstSeen.After(now) {
			continue
		}
		parts := []string{"MAC " + d.MAC}
		if d.Vendor != "" && !strings.EqualFold(d.Vendor, "n/a") {
			parts = append(parts, d.Vendor)
		}
		if d.IP != "" {
			parts = append(parts, d.IP)
		}
		if d.Band != "" {
			parts = append(parts, d.Band)
		}
		if d.Kind != "" && d.Kind != "unknown" {
			parts = append(parts, d.Kind)
		}
		firstSeen := d.FirstSeen.In(loc)
		if _, err := s.AddEvent(Event{
			EventKey: "new:" + d.MAC, Kind: "new_device", DeviceMAC: d.MAC,
			Title: "New device: " + d.DisplayName(), Body: strings.Join(parts, " · "),
			URL: "/devices", CreatedAt: firstSeen,
			ReadAt: &firstSeen, PushedAt: &firstSeen,
		}); err != nil {
			return err
		}
	}
	// Backfilled history is not news. Events delivered immediately on landing
	// have matching timestamps, while normal pushes happen at least a moment
	// later.
	if _, err := s.db.Exec(`UPDATE events SET read_at = created_at
		WHERE read_at IS NULL AND pushed_at = created_at`); err != nil {
		return err
	}
	return nil
}

// Prune deletes closed intervals and old predictions before cutoff.
func (s *Store) Prune(cutoff time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	statements := []string{
		`DELETE FROM device_intervals WHERE end_ts IS NOT NULL AND end_ts < ?`,
		`DELETE FROM person_intervals WHERE end_ts IS NOT NULL AND end_ts < ?`,
		`DELETE FROM predictions WHERE made_at < ?`,
		`DELETE FROM poll_log WHERE ts < ?`,
		`DELETE FROM events WHERE created_at < ?`,
	}
	for _, q := range statements {
		if _, err := s.db.Exec(q, cutoff.Unix()); err != nil {
			return err
		}
	}
	return nil
}
