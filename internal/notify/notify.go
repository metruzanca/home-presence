// Package notify turns presence changes, routines, and new devices into a
// household event log. Delivery to ntfy is intentionally separate.
package notify

import (
	"fmt"
	"log/slog"
	"strings"
	"time"

	"home-presence/internal/presence"
	"home-presence/internal/routines"
	"home-presence/internal/store"
)

// Options controls predictive and new-device events.
type Options struct {
	LateWindow     time.Duration
	ReturnSoonLead time.Duration
	EarlyLate      bool
	NewDevices     bool
}

// Recorder writes events to the store.
type Recorder struct {
	st         *store.Store
	engine     *routines.Engine
	loc        *time.Location
	log        *slog.Logger
	lateWindow time.Duration
	returnLead time.Duration
	earlyLate  bool
	newDevice  bool
}

// NewRecorder builds an event recorder. A nil recorder is not used; callers
// should keep one for the lifetime of the process.
func NewRecorder(st *store.Store, engine *routines.Engine, loc *time.Location, opts Options, log *slog.Logger) *Recorder {
	if opts.LateWindow < 0 {
		opts.LateWindow = 0
	}
	if opts.ReturnSoonLead < 0 {
		opts.ReturnSoonLead = 0
	}
	return &Recorder{
		st: st, engine: engine, loc: loc, log: log,
		lateWindow: opts.LateWindow, returnLead: opts.ReturnSoonLead,
		earlyLate: opts.EarlyLate, newDevice: opts.NewDevices,
	}
}

// OnPersonChange records an arrival or departure for every person.
func (r *Recorder) OnPersonChange(personID int64, home bool, at time.Time) {
	if r == nil {
		return
	}
	name := r.personName(personID)
	if name == "" {
		return
	}
	ivs, err := r.st.PersonIntervals(personID, at.Add(-72*time.Hour), at)
	if err != nil {
		r.log.Warn("event intervals", "person", personID, "err", err)
		return
	}
	_, since, known := presence.Current(ivs, at)
	if !known || since.IsZero() {
		since = at
	}
	url := fmt.Sprintf("/person/%d", personID)
	if home {
		r.record(fmt.Sprintf("arrive:%d:%d", personID, since.Unix()), "arrived", &personID, "",
			name+" arrived", "Arrived at "+r.clock(since)+".", url, "default", false, at)
		return
	}
	body := "Left at " + r.clock(since) + "."
	if res, err := r.engine.Predict(personID, at); err == nil && res != nil && res.Return != nil {
		body += fmt.Sprintf(" Expected back around %s (%s to %s).",
			r.clock(res.Return.At), r.clock(res.Return.Low), r.clock(res.Return.High))
	}
	r.record(fmt.Sprintf("leave:%d:%d", personID, since.Unix()), "left", &personID, "",
		name+" left", body, url, "default", false, at)
}

// OnNewDevice records every device the collector sees for the first time.
func (r *Recorder) OnNewDevice(mac string) {
	if r == nil || !r.newDevice {
		return
	}
	d, err := r.st.Device(mac)
	if err != nil {
		r.log.Warn("new device lookup", "mac", mac, "err", err)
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
	if d.Kind != "" && d.Kind != "unknown" {
		parts = append(parts, d.Kind)
	} else {
		parts = append(parts, "type unknown")
	}
	r.record("new:"+d.MAC, "new_device", nil, d.MAC, "New device: "+d.DisplayName(),
		strings.Join(parts, " · "), "/devices", "default", false, time.Now())
}

// CheckPredictions records return-soon and late events for anyone away with a
// usable prediction. It is safe to call on every poll.
func (r *Recorder) CheckPredictions(now time.Time) {
	if r == nil {
		return
	}
	people, err := r.st.People()
	if err != nil {
		r.log.Warn("prediction check people", "err", err)
		return
	}
	for _, p := range people {
		res, err := r.engine.Predict(p.ID, now)
		if err != nil || res == nil || res.State != "away" || res.Return == nil || res.Learning {
			continue
		}
		if res.Since.IsZero() || res.Return.At.IsZero() || res.Return.Support < 3 {
			continue
		}
		expectedHigh := res.Return.ExpectedHigh
		if expectedHigh.IsZero() {
			expectedHigh = res.Return.High
		}
		if expectedHigh.IsZero() {
			expectedHigh = res.Return.At
		}
		expectedLow := res.Return.ExpectedLow
		if expectedLow.IsZero() {
			expectedLow = res.Return.Low
		}
		url := fmt.Sprintf("/person/%d", p.ID)
		keyBase := fmt.Sprintf("%d:%d", p.ID, res.Since.Unix())
		if now.After(expectedHigh.Add(r.lateWindow)) {
			early := res.Return.Confidence == "low"
			if early && !r.earlyLate {
				continue
			}
			title := p.Name + " is likely late"
			body := fmt.Sprintf("Expected between %s and %s. Still away at %s.",
				r.clock(expectedLow), r.clock(expectedHigh), r.clock(now))
			if early {
				title = p.Name + " might be late"
				body += " Early estimate."
			}
			r.record("late:"+keyBase, "late", &p.ID, "", title, body, url, "high", early, now)
			continue
		}
		if now.Before(res.Return.At.Add(-r.returnLead)) {
			continue
		}
		r.record("soon:"+keyBase, "return_soon", &p.ID, "",
			p.Name+" is due home soon",
			fmt.Sprintf("Expected around %s (%s to %s).",
				r.clock(res.Return.At), r.clock(res.Return.Low), r.clock(res.Return.High)),
			url, "default", false, now)
	}
}

func (r *Recorder) record(key, kind string, personID *int64, mac, title, body, url, priority string, early bool, at time.Time) {
	inserted, err := r.st.AddEvent(store.Event{
		EventKey: key, Kind: kind, PersonID: personID, DeviceMAC: mac,
		Title: title, Body: body, URL: url, Priority: priority, Early: early, CreatedAt: at,
	})
	if err != nil {
		r.log.Warn("event insert", "kind", kind, "err", err)
		return
	}
	if inserted {
		r.log.Info("event", "kind", kind, "title", title)
	}
}

func (r *Recorder) personName(id int64) string {
	people, err := r.st.People()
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

func (r *Recorder) clock(t time.Time) string {
	return t.In(r.loc).Format("15:04")
}
