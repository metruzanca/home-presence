// Package notify turns presence changes and new devices into in-app
// notifications. Delivery to an external service is intentionally separate.
package notify

import (
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"home-presence/internal/presence"
	"home-presence/internal/routines"
	"home-presence/internal/store"
)

// Notifier applies the household notification rules. A nil Notifier is safe to
// call and does nothing.
type Notifier struct {
	st        *store.Store
	engine    *routines.Engine
	loc       *time.Location
	log       *slog.Logger
	recipient store.Person
	lateAfter time.Duration
	earlyLate bool
	newDevice bool
	quiet     *quietWindow
}

// New builds a notifier. An empty recipient means notifications are disabled.
func New(st *store.Store, engine *routines.Engine, loc *time.Location, recipient, quietHours string, lateAfter time.Duration, earlyLate, newDevice bool, log *slog.Logger) (*Notifier, error) {
	recipient = strings.TrimSpace(recipient)
	if recipient == "" {
		return nil, nil
	}
	people, err := st.People()
	if err != nil {
		return nil, err
	}
	p := matchPerson(people, recipient)
	if p == nil {
		return nil, fmt.Errorf("recipient %q not found", recipient)
	}
	quiet, err := parseQuiet(quietHours)
	if err != nil {
		return nil, err
	}
	if lateAfter < time.Minute {
		lateAfter = 15 * time.Minute
	}
	return &Notifier{
		st: st, engine: engine, loc: loc, log: log,
		recipient: *p, lateAfter: lateAfter, earlyLate: earlyLate,
		newDevice: newDevice, quiet: quiet,
	}, nil
}

// RecipientName returns the configured recipient's name.
func (n *Notifier) RecipientName() string {
	if n == nil {
		return ""
	}
	return n.recipient.Name
}

// OnPersonChange records arrival and departure notifications for people other
// than the recipient, only while the recipient is away. Late returns are
// handled by CheckLate.
func (n *Notifier) OnPersonChange(personID int64, home bool, at time.Time) {
	if n == nil || personID == n.recipient.ID {
		return
	}
	name := n.personName(personID)
	if name == "" {
		return
	}
	if !n.recipientAway(at) {
		return
	}
	ivs, err := n.st.PersonIntervals(personID, at.Add(-72*time.Hour), at)
	if err != nil {
		n.log.Warn("notification intervals", "person", personID, "err", err)
		return
	}
	_, since, known := presence.Current(ivs, at)
	if !known {
		since = at
	}
	url := fmt.Sprintf("/person/%d", personID)
	if home {
		n.record(fmt.Sprintf("arrive:%d:%d", personID, since.Unix()), "arrived", &personID, "",
			name+" is home", "Arrived at "+n.clock(since)+".", url, "low", false, at)
		return
	}
	body := "Left at " + n.clock(since) + "."
	if res, err := n.engine.Predict(personID, at); err == nil && res != nil && res.Return != nil {
		body += fmt.Sprintf(" Expected back around %s (%s to %s).",
			n.clock(res.Return.At), n.clock(res.Return.Low), n.clock(res.Return.High))
	}
	n.record(fmt.Sprintf("leave:%d:%d", personID, since.Unix()), "left", &personID, "",
		name+" left", body, url, "low", false, at)
}

// CheckLate records a late notification once an expected return window plus the
// grace period has passed. It is safe to call on every poll.
func (n *Notifier) CheckLate(now time.Time) {
	if n == nil {
		return
	}
	people, err := n.st.People()
	if err != nil {
		n.log.Warn("late check people", "err", err)
		return
	}
	for _, p := range people {
		if p.ID == n.recipient.ID {
			continue
		}
		res, err := n.engine.Predict(p.ID, now)
		if err != nil || res == nil || res.State != "away" || res.Return == nil {
			continue
		}
		if now.Before(res.Return.High.Add(n.lateAfter)) {
			continue
		}
		early := res.Learning || res.Return.Confidence == "low"
		if early && !n.earlyLate {
			continue
		}
		title := p.Name + " is late"
		body := fmt.Sprintf("Expected back around %s (%s to %s). Still away at %s.",
			n.clock(res.Return.At), n.clock(res.Return.Low), n.clock(res.Return.High), n.clock(now))
		if early {
			title = p.Name + " might be late"
			body += " Early estimate; still learning."
		}
		n.record(fmt.Sprintf("late:%d:%d", p.ID, res.Since.Unix()), "late", &p.ID, "",
			title, body, fmt.Sprintf("/person/%d", p.ID), "high", early, now)
	}
}

// OnNewDevice records a notification for a new, stable, named device.
func (n *Notifier) OnNewDevice(mac string) {
	if n == nil || !n.newDevice {
		return
	}
	d, err := n.st.Device(mac)
	if err != nil {
		n.log.Warn("new device lookup", "mac", mac, "err", err)
		return
	}
	if isRandomMAC(d.MAC) {
		return
	}
	name, ok := stableName(*d)
	if !ok {
		return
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
	n.record("new:"+d.MAC, "new_device", nil, d.MAC, "New device: "+name,
		strings.Join(parts, " · "), "/devices", "default", false, time.Now())
}

func (n *Notifier) record(key, kind string, personID *int64, mac, title, body, url, priority string, early bool, at time.Time) {
	quiet := n.quiet != nil && n.quiet.contains(at.In(n.loc))
	inserted, err := n.st.AddNotification(store.Notification{
		EventKey: key, Kind: kind, PersonID: personID, DeviceMAC: mac,
		Title: title, Body: body, URL: url, Priority: priority, Early: early,
		Quiet: quiet, CreatedAt: at,
	})
	if err != nil {
		n.log.Warn("notification insert", "kind", kind, "err", err)
		return
	}
	if inserted {
		n.log.Info("notification", "kind", kind, "title", title, "quiet", quiet)
	}
}

func (n *Notifier) recipientAway(at time.Time) bool {
	ivs, err := n.st.PersonIntervals(n.recipient.ID, at.Add(-72*time.Hour), at)
	if err != nil {
		n.log.Warn("recipient intervals", "err", err)
		return false
	}
	home, _, known := presence.Current(ivs, at)
	return known && !home
}

func (n *Notifier) personName(id int64) string {
	people, err := n.st.People()
	if err != nil {
		return ""
	}
	for _, p := range people {
		if p.ID == id {
			return p.Name
		}
	}
	return ""
}

func (n *Notifier) clock(t time.Time) string {
	return t.In(n.loc).Format("15:04")
}

func matchPerson(people []store.Person, value string) *store.Person {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	if id, err := strconv.ParseInt(value, 10, 64); err == nil {
		for i := range people {
			if people[i].ID == id {
				return &people[i]
			}
		}
	}
	for i := range people {
		if strings.EqualFold(people[i].Name, value) || strings.EqualFold(people[i].Slug, value) {
			return &people[i]
		}
		if strings.HasPrefix(strings.ToLower(people[i].Slug), strings.ToLower(value)+"-") {
			return &people[i]
		}
	}
	return nil
}

type quietWindow struct {
	start, end int // minutes after local midnight
}

func parseQuiet(s string) (*quietWindow, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	parts := strings.SplitN(s, "-", 2)
	if len(parts) != 2 {
		return nil, fmt.Errorf("QUIET_HOURS must be HH:MM-HH:MM")
	}
	start, err := parseClock(parts[0])
	if err != nil {
		return nil, fmt.Errorf("quiet hours: %w", err)
	}
	end, err := parseClock(parts[1])
	if err != nil {
		return nil, fmt.Errorf("quiet hours: %w", err)
	}
	if start == end {
		return nil, fmt.Errorf("quiet hours start and end are equal")
	}
	return &quietWindow{start: start, end: end}, nil
}

func parseClock(s string) (int, error) {
	parts := strings.SplitN(strings.TrimSpace(s), ":", 2)
	if len(parts) != 2 {
		return 0, fmt.Errorf("invalid time %q", s)
	}
	h, err := strconv.Atoi(parts[0])
	if err != nil || h < 0 || h > 23 {
		return 0, fmt.Errorf("invalid hour %q", parts[0])
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil || m < 0 || m > 59 {
		return 0, fmt.Errorf("invalid minute %q", parts[1])
	}
	return h*60 + m, nil
}

func (q *quietWindow) contains(t time.Time) bool {
	m := t.Hour()*60 + t.Minute()
	if q.start < q.end {
		return m >= q.start && m < q.end
	}
	return m >= q.start || m < q.end
}

func isRandomMAC(mac string) bool {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 {
		return true
	}
	return hw[0]&0x02 != 0
}

func stableName(d store.Device) (string, bool) {
	for _, s := range []string{d.Name, d.Hostname} {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(s), "unknown_") {
			continue
		}
		if strings.EqualFold(s, d.MAC) {
			continue
		}
		if _, err := net.ParseMAC(s); err == nil {
			continue
		}
		if net.ParseIP(s) != nil {
			continue
		}
		return s, true
	}
	return "", false
}
