package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"home-presence/internal/routines"
	"home-presence/internal/store"
)

type apiEstimate struct {
	At         string `json:"at,omitempty"`
	When       string `json:"when,omitempty"`
	Low        string `json:"low,omitempty"`
	High       string `json:"high,omitempty"`
	Confidence string `json:"confidence,omitempty"`
	Basis      string `json:"basis,omitempty"`
	Support    int    `json:"support"`
}

type apiDevice struct {
	MAC      string `json:"mac"`
	IP       string `json:"ip,omitempty"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Vendor   string `json:"vendor,omitempty"`
	OwnerID  *int64 `json:"owner_id"`
	Owner    string `json:"owner,omitempty"`
	Online   bool   `json:"online"`
	Band     string `json:"band,omitempty"`
	Signal   int    `json:"signal_dbm,omitempty"`
	Presence bool   `json:"presence"`
	LastSeen string `json:"last_seen,omitempty"`
}

type apiPerson struct {
	ID        int64        `json:"id"`
	Name      string       `json:"name"`
	Slug      string       `json:"slug"`
	Color     string       `json:"color"`
	State     string       `json:"state"`
	Since     string       `json:"since,omitempty"`
	AwayForS  int64        `json:"away_for_s,omitempty"`
	Return    *apiEstimate `json:"return,omitempty"`
	NextLeave *apiEstimate `json:"next_leave,omitempty"`
	DayType   string       `json:"day_type,omitempty"`
	Marker    string       `json:"marker,omitempty"`
	Learning  bool         `json:"learning"`
	Note      string       `json:"note,omitempty"`
	Devices   []apiDevice  `json:"devices,omitempty"`

	CycleMode           string `json:"cycle_mode,omitempty"`
	CycleWeeks          int    `json:"cycle_weeks,omitempty"`
	CycleAnchor         string `json:"cycle_anchor,omitempty"`
	EffectiveCycleWeeks int    `json:"effective_cycle_weeks,omitempty"`
	DetectedCycleWeeks  int    `json:"detected_cycle_weeks,omitempty"`
	DetectedConfidence  string `json:"detected_confidence,omitempty"`
}

type apiRouterStatus struct {
	OK        bool   `json:"ok"`
	LastPoll  string `json:"last_poll,omitempty"`
	AgeS      int64  `json:"age_s"`
	Devices   int    `json:"devices"`
	Stations  int    `json:"stations"`
	Failures  int    `json:"failures"`
	LastError string `json:"last_error,omitempty"`
}

type apiState struct {
	GeneratedAt  string          `json:"generated_at"`
	People       []apiPerson     `json:"people"`
	Unassigned   []apiDevice     `json:"unassigned_devices"`
	Router       apiRouterStatus `json:"router"`
	EventsUnread int             `json:"events_unread"`
}

func (s *Server) handleAPIState(w http.ResponseWriter, r *http.Request) {
	people, err := s.st.People()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	devices, err := s.st.Devices()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	owners := map[int64]string{}
	for _, p := range people {
		owners[p.ID] = p.Name
	}

	out := apiState{
		GeneratedAt: time.Now().In(s.loc).Format(time.RFC3339),
		People:      []apiPerson{},
		Unassigned:  []apiDevice{},
	}
	if n, err := s.st.EventUnreadCount(); err == nil {
		out.EventsUnread = n
	}
	for _, p := range people {
		ap := apiPerson{ID: p.ID, Name: p.Name, Slug: p.Slug, Color: p.Color,
			CycleMode: p.CycleMode, CycleWeeks: p.CycleWeeks}
		if !p.CycleAnchor.IsZero() {
			ap.CycleAnchor = p.CycleAnchor.In(s.loc).Format("2006-01-02")
		}
		res, err := s.engine.Predict(p.ID, time.Now())
		if err == nil && res != nil {
			ap.State = res.State
			ap.Learning = res.Learning
			ap.Note = res.Note
			ap.DayType = res.DayType
			ap.Marker = res.Marker
			ap.AwayForS = int64(res.AwayFor.Seconds())
			if !res.Since.IsZero() {
				ap.Since = res.Since.In(s.loc).Format(time.RFC3339)
			}
			ap.Return = s.apiEst(res.Return)
			ap.NextLeave = s.apiEst(res.NextLeave)
		}
		if m, err := s.engine.Model(p.ID); err == nil && m != nil {
			ap.EffectiveCycleWeeks = m.CycleWeeks
			ap.DetectedCycleWeeks = m.DetectedWeeks
			ap.DetectedConfidence = m.DetectedConfidence
		}
		for _, d := range devices {
			if d.PersonID != nil && *d.PersonID == p.ID {
				ap.Devices = append(ap.Devices, s.apiDev(d, owners))
			}
		}
		out.People = append(out.People, ap)
	}
	for _, d := range devices {
		if d.PersonID == nil && !d.Ignored && d.Kind != "infra" {
			out.Unassigned = append(out.Unassigned, s.apiDev(d, owners))
		}
	}
	st := s.col.Status()
	poll, _ := s.st.LastPoll()
	out.Router = apiRouterStatus{
		OK: st.Failures == 0 && !st.LastOK.IsZero(), Failures: st.Failures,
		LastError: st.LastErr, AgeS: int64(time.Since(st.LastOK).Seconds()),
		Devices: poll.Devices, Stations: poll.Stations,
	}
	if !st.LastOK.IsZero() {
		out.Router.LastPoll = st.LastOK.In(s.loc).Format(time.RFC3339)
	}
	writeJSON(w, 200, out)
}

func (s *Server) apiEst(e *routines.Estimate) *apiEstimate {
	if e == nil {
		return nil
	}
	return &apiEstimate{
		At: e.At.In(s.loc).Format(time.RFC3339), When: s.when(e.At), Low: e.Low.In(s.loc).Format(time.RFC3339),
		High: e.High.In(s.loc).Format(time.RFC3339), Confidence: e.Confidence,
		Basis: e.Basis, Support: e.Support,
	}
}

func (s *Server) apiDev(d store.Device, owners map[int64]string) apiDevice {
	out := apiDevice{
		MAC: d.MAC, IP: d.IP, Name: d.DisplayName(), Kind: d.Kind, Vendor: d.Vendor, OwnerID: d.PersonID,
		Online: d.Online, Band: d.Band, Signal: d.Signal,
		Presence: d.CountsForPresence(),
	}
	if d.PersonID != nil {
		out.Owner = owners[*d.PersonID]
	}
	if !d.LastSeen.IsZero() {
		out.LastSeen = d.LastSeen.In(s.loc).Format(time.RFC3339)
	}
	return out
}

type apiRoutineModel struct {
	PersonID           int64             `json:"person_id"`
	Learning           bool              `json:"learning"`
	TotalDays          int               `json:"total_days"`
	CycleWeeks         int               `json:"cycle_weeks"`
	CycleMode          string            `json:"cycle_mode"`
	CycleAnchor        string            `json:"cycle_anchor,omitempty"`
	DetectedWeeks      int               `json:"detected_weeks"`
	DetectedConfidence string            `json:"detected_confidence"`
	Weekdays           []apiWeekday      `json:"weekdays"`
	DayTypes           []apiDayType      `json:"day_types"`
	DayMarkers         []store.DayMarker `json:"day_markers,omitempty"`
	GeneratedAt        string            `json:"generated_at"`
}

type apiWeekday struct {
	Weekday  int     `json:"weekday"`
	Key      int     `json:"key"`
	Week     int     `json:"week"`
	Name     string  `json:"name"`
	Samples  int     `json:"samples"`
	AwayFrac float64 `json:"away_fraction_06_20"`
}

type apiDayType struct {
	Name     string     `json:"name"`
	Weekdays []string   `json:"weekdays"`
	Blocks   []apiBlock `json:"blocks"`
	Samples  int        `json:"samples"`
}

type apiBlock struct {
	Leave      string  `json:"leave"`
	Return     string  `json:"return"`
	LeaveRange string  `json:"leave_range"`
	Support    int     `json:"support"`
	Typical    float64 `json:"typical_leave_minutes"`
}

func (s *Server) handleAPIRoutines(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	m, err := s.engine.Model(id)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	out := apiRoutineModel{
		PersonID: id, Learning: m.Learning, TotalDays: m.TotalDays,
		CycleWeeks: m.CycleWeeks, CycleMode: m.CycleMode,
		DetectedWeeks: m.DetectedWeeks, DetectedConfidence: m.DetectedConfidence,
		GeneratedAt: m.GeneratedAt.In(s.loc).Format(time.RFC3339),
		Weekdays:    []apiWeekday{}, DayTypes: []apiDayType{}, DayMarkers: m.Markers,
	}
	if !m.CycleAnchor.IsZero() {
		out.CycleAnchor = m.CycleAnchor.In(s.loc).Format("2006-01-02")
	}
	for k := 0; k < m.Keys; k++ {
		out.Weekdays = append(out.Weekdays, apiWeekday{
			Weekday: k % 7, Key: k, Week: k / 7,
			Name:     routines.KeyDisplay(k, m.CycleWeeks),
			Samples:  m.Days[k].Samples,
			AwayFrac: m.Days[k].AwayFrac,
		})
	}
	for _, dt := range m.Types {
		at := apiDayType{Name: dt.Name, Samples: dt.Samples, Weekdays: []string{}, Blocks: []apiBlock{}}
		for _, k := range dt.Keys {
			at.Weekdays = append(at.Weekdays, routines.KeyDisplay(k, m.CycleWeeks))
		}
		for _, b := range dt.Blocks {
			at.Blocks = append(at.Blocks, apiBlock{
				Leave:   routines.MinutesLabel(b.StartMin),
				Return:  routines.MinutesLabel(b.EndMin),
				Support: b.SupportDays,
				Typical: b.StartMin,
				LeaveRange: fmt.Sprintf("%s-%s",
					routines.MinutesLabel(quantileMin(b.Departures, 0.2)),
					routines.MinutesLabel(quantileMin(b.Departures, 0.8))),
			})
		}
		out.DayTypes = append(out.DayTypes, at)
	}
	writeJSON(w, 200, out)
}

// quantileMin is a small wrapper so the web layer does not need the internal
// weighted-statistics helpers.
func quantileMin(events []routines.Event, q float64) float64 {
	if len(events) == 0 {
		return 0
	}
	vals := make([]float64, 0, len(events))
	for _, e := range events {
		vals = append(vals, e.Min)
	}
	// Plain quantile is fine for a display-only range.
	for i := 0; i < len(vals); i++ {
		for j := i + 1; j < len(vals); j++ {
			if vals[j] < vals[i] {
				vals[i], vals[j] = vals[j], vals[i]
			}
		}
	}
	idx := int(float64(len(vals)-1) * q)
	return vals[idx]
}

func (s *Server) handleAPIPredictions(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	preds, err := s.st.RecentPredictions(id, 50)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if preds == nil {
		preds = []store.Prediction{}
	}
	writeJSON(w, 200, map[string]any{"person_id": id, "predictions": preds})
}

func (s *Server) handleAPIAssignDevice(w http.ResponseWriter, r *http.Request) {
	mac := r.PathValue("mac")
	var body struct {
		PersonID *int64 `json:"person_id"`
		Kind     string `json:"kind"`
		Presence *bool  `json:"presence"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid json"})
		return
	}
	kind := body.Kind
	if kind == "" {
		kind = "unknown"
	}
	presence := true
	if body.Presence != nil {
		presence = *body.Presence
	}
	ignored := true
	if kind == store.PresenceKind {
		ignored = !presence
	}
	if err := s.st.SetDeviceOwner(mac, body.PersonID, kind, ignored); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if body.PersonID != nil {
		s.engine.Invalidate(*body.PersonID)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "mac": mac})
}

func (s *Server) handleAPICreatePerson(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid json"})
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeJSON(w, 400, map[string]string{"error": "name required"})
		return
	}
	color := body.Color
	if color == "" {
		color = colorFor(name)
	}
	p, err := s.st.CreatePerson(name, slugify(name), color)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 201, p)
}

func (s *Server) handleAPIAddDayMarker(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Kind string `json:"kind"`
		Day  string `json:"day"`
		Note string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid json"})
		return
	}
	if !store.ValidDayMarkerKind(body.Kind) {
		writeJSON(w, 400, map[string]string{"error": "kind must be scheduled or oneoff"})
		return
	}
	day, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(body.Day), s.loc)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "day must be YYYY-MM-DD"})
		return
	}
	marker, err := s.st.AddDayMarker(id, body.Kind, day.Format("2006-01-02"), body.Note)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	s.engine.Invalidate(id)
	writeJSON(w, 201, marker)
}

func (s *Server) handleAPIDeleteDayMarker(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	markerID, err := strconv.ParseInt(r.PathValue("markerID"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.st.DeleteDayMarker(id, markerID); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	s.engine.Invalidate(id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleAPIEvents(w http.ResponseWriter, r *http.Request) {
	query := store.EventQuery{Limit: 100, UnreadOnly: r.URL.Query().Get("unread") == "1"}
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			query.Limit = n
		}
	}
	if v := r.URL.Query().Get("before"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			query.BeforeID = n
		}
	}
	if v := r.URL.Query().Get("person"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			query.PersonID = &n
		}
	}
	switch kind := r.URL.Query().Get("kind"); kind {
	case "new_device", "late", "return_soon", "prediction":
		query.Kind = kind
	}
	list, err := s.st.Events(query)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if list == nil {
		list = []store.Event{}
	}
	writeJSON(w, 200, map[string]any{"events": list})
}

func (s *Server) handleAPIEventCount(w http.ResponseWriter, r *http.Request) {
	n, err := s.st.EventUnreadCount()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]int{"unread": n})
}

func (s *Server) handleAPIEventsReadAll(w http.ResponseWriter, r *http.Request) {
	if err := s.st.MarkAllEventsRead(time.Now()); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleAPIEventRead(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.st.MarkEventRead(id, time.Now()); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
