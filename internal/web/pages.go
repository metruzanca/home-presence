package web

import (
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"home-presence/internal/presence"
	"home-presence/internal/routines"
	"home-presence/internal/store"
)

type estimateView struct {
	At         string
	When       string
	Low        string
	High       string
	Confidence string
	Basis      string
	Support    int
}

type deviceView struct {
	MAC      string
	IP       string
	Name     string
	Kind     string
	Vendor   string
	OwnerID  int64
	Owner    string
	Online   bool
	Band     string
	Signal   int
	LastSeen string
	Presence bool
}

type episodeView struct {
	Date     string
	Leave    string
	Return   string
	Duration string
	Open     bool
}

type blockView struct {
	Leave   string
	Return  string
	Support int
}

type typeView struct {
	Name     string
	Weekdays string
	Blocks   []blockView
	Samples  int
}

type accuracyView struct {
	Resolved int
	MAE      string
	Last     []predictionView
}

type predictionView struct {
	For      string
	Range    string
	Error    string
	Resolved bool
}

type markerView struct {
	ID        int64
	Kind      string
	KindLabel string
	Date      string
	Weekday   string
	KeyLabel  string
	Note      string
	Recurring bool
}

type personView struct {
	ID              int64
	Name            string
	Slug            string
	Color           string
	Initial         string
	State           string
	StateWord       string
	Since           string
	AwayFor         string
	Return          *estimateView
	NextLeave       *estimateView
	DayType         string
	Marker          string
	Learning        bool
	Note            string
	Devices         []deviceView
	PresenceDevices []deviceView
	OtherDevices    []deviceView
	Samples         int
	Today           bool
	CycleWeeks      int
	CycleLabel      string
	CycleMode       string
	CycleAnchor     string
	DetectedWeeks   int
	DetectedConf    string
	Heatmap         template.HTML
	Strip           template.HTML
	Episodes        []episodeView
	Routine         []typeView
	Accuracy        accuracyView
	Prob            []probView
	Markers         []markerView
}

type probView struct {
	At    time.Time
	Label string
	P     float64
}

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

type healthView struct {
	OK          bool
	LastPoll    string
	Age         string
	Devices     int
	Stations    int
	Err         string
	Failures    int
	PollSeconds int
}

type indexData struct {
	Base
	People    []personView
	Online    int
	Total     int
	DataSince string
}

type historyData struct {
	Base
	Events       []eventView
	People       []store.Person
	FilterPerson int64
	FilterKind   string
	HasMore      bool
	NextURL      string
}

type eventView struct {
	ID        int64
	Kind      string
	KindLabel string
	Title     string
	Body      string
	URL       string
	Clock     string
	Ago       string
	Early     bool
	Unread    bool
}

type personData struct {
	Base
	Person personView
}

type devicesData struct {
	Base
	People  []store.Person
	Devices []deviceView
	Kinds   []string
}

type settingsData struct {
	Base
	People []store.Person
	Health healthView
	Config map[string]string
}

// Base is shared template data.
type Base struct {
	Title        string
	Nav          string
	Now          time.Time
	TZ           string
	Health       healthView
	Unread       int
	AssetVersion string
}

func (s *Server) base(title, nav string) Base {
	b := Base{Title: title, Nav: nav, Now: time.Now().In(s.loc), TZ: s.loc.String(), Health: s.health(), AssetVersion: s.assetVersion}
	if n, err := s.st.EventUnreadCount(); err == nil {
		b.Unread = n
	}
	return b
}

func (s *Server) health() healthView {
	st := s.col.Status()
	poll, _ := s.st.LastPoll()
	h := healthView{
		OK:          st.Failures == 0 && !st.LastOK.IsZero(),
		Failures:    st.Failures,
		Err:         st.LastErr,
		Devices:     poll.Devices,
		Stations:    poll.Stations,
		PollSeconds: int(s.cfg.PollInterval.Seconds()),
	}
	if !st.LastOK.IsZero() {
		h.LastPoll = s.clock(st.LastOK)
		h.Age = durText(time.Since(st.LastOK))
	}
	return h
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	people, err := s.st.People()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	devices, err := s.st.Devices()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	ownerNames := map[int64]string{}
	for _, p := range people {
		ownerNames[p.ID] = p.Name
	}
	var (
		views  []personView
		online int
	)
	for _, d := range devices {
		if d.Online {
			online++
		}
	}
	for _, p := range people {
		views = append(views, s.personView(p, devices, ownerNames))
	}
	s.render(w, "index.html", indexData{
		Base:      s.base("Home", "home"),
		People:    views,
		Online:    online,
		Total:     len(devices),
		DataSince: s.dataSince(),
	})
}

func (s *Server) handlePerson(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	people, _ := s.st.People()
	var person *store.Person
	for i := range people {
		if people[i].ID == id {
			person = &people[i]
		}
	}
	if person == nil {
		http.NotFound(w, r)
		return
	}
	devices, _ := s.st.Devices()
	ownerNames := map[int64]string{}
	for _, p := range people {
		ownerNames[p.ID] = p.Name
	}
	s.render(w, "person.html", personData{
		Base:   s.base(person.Name, "person"),
		Person: s.personView(*person, devices, ownerNames),
	})
}

var deviceKinds = []string{
	"phone", "tablet", "laptop", "desktop", "server", "console",
	"tv", "speaker", "camera", "printer", "nas", "router", "iot",
	"infra", "unknown",
}

func (s *Server) handleNotifications(w http.ResponseWriter, r *http.Request) {
	query := store.EventQuery{Limit: 101}
	if v := r.URL.Query().Get("before"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			query.BeforeID = n
		}
	}
	var filterPerson int64
	if v := r.URL.Query().Get("person"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			filterPerson = n
			query.PersonID = &n
		}
	}
	filterKind := r.URL.Query().Get("kind")
	switch filterKind {
	case "new_device", "late", "return_soon", "prediction":
		query.Kind = filterKind
	default:
		filterKind = ""
	}
	list, err := s.st.Events(query)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	hasMore := len(list) > 100
	if hasMore {
		list = list[:100]
	}
	views := make([]eventView, 0, len(list))
	for _, e := range list {
		views = append(views, eventView{
			ID: e.ID, Kind: e.Kind, KindLabel: eventKind(e.Kind), Title: e.Title, Body: e.Body,
			URL: e.URL, Clock: s.date(e.CreatedAt) + " " + s.clock(e.CreatedAt),
			Ago: s.rel(e.CreatedAt), Early: e.Early, Unread: e.ReadAt == nil,
		})
	}
	people, _ := s.st.People()
	data := historyData{
		Base: s.base("History", "notifications"), Events: views, People: people,
		FilterPerson: filterPerson, FilterKind: filterKind, HasMore: hasMore,
	}
	if hasMore && len(list) > 0 {
		values := url.Values{}
		values.Set("before", strconv.FormatInt(list[len(list)-1].ID, 10))
		if filterPerson > 0 {
			values.Set("person", strconv.FormatInt(filterPerson, 10))
		}
		if filterKind != "" {
			values.Set("kind", filterKind)
		}
		data.NextURL = "/notifications?" + values.Encode()
	}
	s.render(w, "notifications.html", data)
}

func (s *Server) handleNotificationsReadAll(w http.ResponseWriter, r *http.Request) {
	if err := s.st.MarkAllEventsRead(time.Now()); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	http.Redirect(w, r, "/notifications", http.StatusSeeOther)
}

func (s *Server) handleNotificationRead(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.st.MarkEventRead(id, time.Now()); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	http.Redirect(w, r, "/notifications", http.StatusSeeOther)
}

func eventKind(kind string) string {
	switch kind {
	case "arrived":
		return "Arrived"
	case "left":
		return "Left"
	case "return_soon":
		return "Due home"
	case "late":
		return "Late"
	case "new_device":
		return "New device"
	default:
		return kind
	}
}

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	people, _ := s.st.People()
	devices, _ := s.st.Devices()
	ownerNames := map[int64]string{}
	for _, p := range people {
		ownerNames[p.ID] = p.Name
	}
	var views []deviceView
	for _, d := range devices {
		views = append(views, s.deviceView(d, ownerNames))
	}
	sort.SliceStable(views, func(i, j int) bool {
		if views[i].Online != views[j].Online {
			return views[i].Online
		}
		if views[i].Owner != views[j].Owner {
			return views[i].Owner < views[j].Owner
		}
		return views[i].Name < views[j].Name
	})
	s.render(w, "devices.html", devicesData{
		Base: s.base("Devices", "devices"), People: people, Devices: views,
		Kinds: deviceKinds,
	})
}

func cycleSummary(m *routines.PersonModel) string {
	if m.CycleWeeks > 1 {
		base := fmt.Sprintf("%d-week cycle", m.CycleWeeks)
		switch m.CycleMode {
		case "manual":
			return base + " (manual)"
		case "off":
			return "weekly (cycle off)"
		default:
			if m.DetectedConfidence != "" {
				return base + " (auto, " + m.DetectedConfidence + ")"
			}
			return base + " (auto)"
		}
	}
	if m.DetectedWeeks > 1 {
		return fmt.Sprintf("weekly, possible %d-week cycle (%s)", m.DetectedWeeks, m.DetectedConfidence)
	}
	return "weekly"
}

func (s *Server) handleUpdatePersonCycle(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", 400)
		return
	}
	mode := r.FormValue("cycle_mode")
	weeks, _ := strconv.Atoi(r.FormValue("cycle_weeks"))
	if weeks < 1 || weeks > 4 {
		weeks = 1
	}
	var anchor time.Time
	if v := strings.TrimSpace(r.FormValue("cycle_anchor")); v != "" {
		if t, err := time.ParseInLocation("2006-01-02", v, s.loc); err == nil {
			anchor = t
		}
	}
	if anchor.IsZero() {
		// A cycle has to start somewhere. Default to this week so Week A means
		// the current week and the labels stay meaningful.
		now := time.Now().In(s.loc)
		offset := (int(now.Weekday()) + 6) % 7
		anchor = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.loc).AddDate(0, 0, -offset)
	}
	if err := s.st.UpdatePersonCycle(id, mode, weeks, anchor); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.engine.Invalidate(id)
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

func (s *Server) handleAddDayMarker(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", 400)
		return
	}
	kind := r.FormValue("kind")
	if !store.ValidDayMarkerKind(kind) {
		http.Error(w, "bad marker kind", 400)
		return
	}
	day, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(r.FormValue("day")), s.loc)
	if err != nil {
		http.Error(w, "bad date", 400)
		return
	}
	if _, err := s.st.AddDayMarker(id, kind, day.Format("2006-01-02"), r.FormValue("note")); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.engine.Invalidate(id)
	http.Redirect(w, r, fmt.Sprintf("/person/%d", id), http.StatusSeeOther)
}

func (s *Server) handleDeleteDayMarker(w http.ResponseWriter, r *http.Request) {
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
		http.Error(w, err.Error(), 500)
		return
	}
	s.engine.Invalidate(id)
	http.Redirect(w, r, fmt.Sprintf("/person/%d", id), http.StatusSeeOther)
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	people, _ := s.st.People()
	// Refresh detection results before showing the forms.
	for _, p := range people {
		_, _ = s.engine.Model(p.ID)
	}
	if refreshed, err := s.st.People(); err == nil {
		people = refreshed
	}
	s.render(w, "settings.html", settingsData{
		Base:   s.base("Settings", "settings"),
		People: people,
		Health: s.health(),
		Config: map[string]string{
			"Router":        s.cfg.RouterURL,
			"Poll interval": s.cfg.PollInterval.String(),
			"Grace period":  s.cfg.GraceOff.String(),
			"Minimum trip":  s.cfg.MinEpisode.String(),
			"Timezone":      s.loc.String(),
			"Database":      s.cfg.DBPath,
			"API token":     yesNo(s.cfg.APIToken != ""),
			"Mock mode":     yesNo(s.cfg.DevMock),
		},
	})
}

func yesNo(b bool) string {
	if b {
		return "enabled"
	}
	return "not set"
}

func (s *Server) deviceView(d store.Device, owners map[int64]string) deviceView {
	var owner string
	var ownerID int64
	if d.PersonID != nil {
		ownerID = *d.PersonID
		owner = owners[*d.PersonID]
	}
	presence := d.CountsForPresence()
	return deviceView{
		MAC: d.MAC, IP: d.IP, Name: d.DisplayName(), Kind: d.Kind, Vendor: d.Vendor, Owner: owner, OwnerID: ownerID,
		Online: d.Online, Band: d.Band, Signal: d.Signal,
		LastSeen: s.rel(d.LastSeen), Presence: presence,
	}
}

func (s *Server) personView(p store.Person, devices []store.Device, owners map[int64]string) personView {
	v := personView{
		ID: p.ID, Name: p.Name, Slug: p.Slug, Color: p.Color, Initial: initial(p.Name),
		State: "unknown", StateWord: "Unknown",
	}
	for _, d := range devices {
		if d.PersonID != nil && *d.PersonID == p.ID {
			dv := s.deviceView(d, owners)
			v.Devices = append(v.Devices, dv)
			if dv.Presence {
				v.PresenceDevices = append(v.PresenceDevices, dv)
			} else {
				v.OtherDevices = append(v.OtherDevices, dv)
			}
		}
	}
	res, err := s.engine.Predict(p.ID, time.Now())
	if err == nil && res != nil {
		v.State = res.State
		v.StateWord = titleCase(res.State)
		v.DayType = res.DayType
		v.Marker = res.Marker
		v.Learning = res.Learning
		v.Note = res.Note
		if res.State == "home" {
			v.StateWord = "Home"
		}
		if res.State == "away" {
			v.StateWord = "Away"
			v.AwayFor = durText(res.AwayFor)
		}
		if !res.Since.IsZero() {
			v.Since = s.clock(res.Since)
		}
		v.Return = estimate(res.Return, s)
		v.NextLeave = estimate(res.NextLeave, s)
		for _, pt := range res.HomeProb {
			v.Prob = append(v.Prob, probView{At: pt.At, Label: s.clock(pt.At), P: pt.P})
		}
	}
	v.Strip = s.probStrip(p.Color, v.Prob)

	model, err := s.engine.Model(p.ID)
	if err == nil && model != nil {
		v.Samples = model.TotalDays
		v.Today = model.Today.Active
		v.CycleWeeks = model.CycleWeeks
		v.CycleMode = model.CycleMode
		v.DetectedWeeks = model.DetectedWeeks
		v.DetectedConf = model.DetectedConfidence
		if !model.CycleAnchor.IsZero() {
			v.CycleAnchor = model.CycleAnchor.In(s.loc).Format("2006-01-02")
		}
		v.CycleLabel = cycleSummary(model)
		v.Heatmap = s.heatmap(model, p.Color, time.Now())
		v.Routine = routineViews(model)
	}

	markers, _ := s.st.DayMarkers(p.ID)
	for _, mk := range markers {
		day, err := time.ParseInLocation("2006-01-02", mk.Day, s.loc)
		if err != nil {
			continue
		}
		mv := markerView{
			ID: mk.ID, Kind: mk.Kind, KindLabel: routines.DayMarkerLabel(mk.Kind),
			Date: day.Format("2 Jan 2006"), Weekday: day.Format("Mon"), Note: mk.Note,
		}
		if mk.Kind == store.DayMarkerScheduled {
			mv.Recurring = true
			if model != nil {
				key := routines.KeyForDate(model, day, s.loc)
				mv.KeyLabel = routines.KeyDisplay(key, model.CycleWeeks)
			}
		}
		v.Markers = append(v.Markers, mv)
	}

	// Recent episodes.
	ivs, _ := s.st.PersonIntervals(p.ID, time.Now().Add(-14*24*time.Hour), time.Now())
	eps := presence.Episodes(ivs)
	if len(eps) > 0 {
		// Newest first.
		for i := len(eps) - 1; i >= 0 && len(v.Episodes) < 12; i-- {
			e := eps[i]
			ev := episodeView{Date: s.date(e.Leave), Leave: s.clock(e.Leave), Open: e.Open()}
			if e.Open() {
				ev.Return = "still away"
				ev.Duration = durText(time.Since(e.Leave))
			} else {
				ev.Return = s.clock(e.Return)
				ev.Duration = durText(e.Duration())
			}
			v.Episodes = append(v.Episodes, ev)
		}
	}

	// Prediction accuracy.
	preds, _ := s.st.RecentPredictions(p.ID, 30)
	var sum, n int64
	for _, pr := range preds {
		if pr.ResolvedAt != nil && pr.ErrorS != nil {
			n++
			if *pr.ErrorS < 0 {
				sum -= *pr.ErrorS
			} else {
				sum += *pr.ErrorS
			}
			v.Accuracy.Last = append(v.Accuracy.Last, predictionView{
				For: s.clock(pr.ForAt), Range: s.clock(pr.LowAt) + "-" + s.clock(pr.HighAt),
				Error: durSigned(*pr.ErrorS), Resolved: true,
			})
		}
		if len(v.Accuracy.Last) >= 6 {
			break
		}
	}
	v.Accuracy.Resolved = int(n)
	if n > 0 {
		v.Accuracy.MAE = durText(time.Duration(sum/n) * time.Second)
	}
	return v
}

func (s *Server) when(t time.Time) string {
	local := t.In(s.loc)
	today := time.Now().In(s.loc)
	days := daysBetween(today, local)
	switch days {
	case 0:
		return ""
	case 1:
		return "tomorrow"
	case -1:
		return "yesterday"
	default:
		if days > 1 && days < 7 {
			return local.Format("Mon")
		}
		return local.Format("Mon 2 Jan")
	}
}

func daysBetween(a, b time.Time) int {
	ad := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, a.Location())
	bd := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, b.Location())
	return int(bd.Sub(ad).Hours() / 24)
}

func estimate(e *routines.Estimate, s *Server) *estimateView {
	if e == nil {
		return nil
	}
	return &estimateView{
		At: s.clock(e.At), When: s.when(e.At), Low: s.clock(e.Low), High: s.clock(e.High),
		Confidence: e.Confidence, Basis: e.Basis, Support: e.Support,
	}
}

func routineViews(m *routines.PersonModel) []typeView {
	var out []typeView
	for _, dt := range m.Types {
		tv := typeView{Name: dt.Name, Samples: dt.Samples}
		for _, b := range dt.Blocks {
			tv.Blocks = append(tv.Blocks, blockView{
				Leave:   routines.MinutesLabel(b.StartMin),
				Return:  routines.MinutesLabel(b.EndMin),
				Support: b.SupportDays,
			})
		}
		out = append(out, tv)
	}
	return out
}

func durSigned(sec int64) string {
	d := time.Duration(sec) * time.Second
	if d < 0 {
		return "-" + durText(-d)
	}
	return "+" + durText(d)
}

func (s *Server) dataSince() string {
	// A cheap approximation: the oldest person interval start.
	var oldest *time.Time
	people, _ := s.st.People()
	for _, p := range people {
		ivs, _ := s.st.PersonIntervals(p.ID, time.Now().Add(-90*24*time.Hour), time.Now())
		if len(ivs) > 0 {
			t := ivs[0].Start
			if oldest == nil || t.Before(*oldest) {
				oldest = &t
			}
		}
	}
	if oldest == nil {
		return ""
	}
	return s.date(*oldest)
}

func (s *Server) handleAssignDevice(w http.ResponseWriter, r *http.Request) {
	mac := r.PathValue("mac")
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", 400)
		return
	}
	owner := r.FormValue("person_id")
	var personID *int64
	if owner != "" && owner != "0" {
		id, err := strconv.ParseInt(owner, 10, 64)
		if err != nil {
			http.Error(w, "bad person", 400)
			return
		}
		personID = &id
	}
	kind := r.FormValue("kind")
	if kind == "" {
		kind = "unknown"
	}
	presence := r.FormValue("presence") == "on"
	ignored := true
	if kind == store.PresenceKind {
		ignored = !presence
	}
	if err := s.st.SetDeviceOwner(mac, personID, kind, ignored); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if personID != nil {
		s.engine.Invalidate(*personID)
	}
	http.Redirect(w, r, "/devices", http.StatusSeeOther)
}

func (s *Server) handleCreatePerson(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", 400)
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		http.Error(w, "name required", 400)
		return
	}
	slug := slugify(name)
	if _, err := s.st.CreatePerson(name, slug, colorFor(name)); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

func (s *Server) handleDeletePerson(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.st.DeletePerson(id); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.engine.Invalidate(id)
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '_':
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "person"
	}
	return out + "-" + strconv.FormatInt(time.Now().UnixNano()%1000, 10)
}

var palette = []string{"#5b8def", "#3fb950", "#d29922", "#a371f7", "#f778ba", "#39c5cf"}

func colorFor(name string) string {
	var sum int
	for _, r := range name {
		sum += int(r)
	}
	return palette[sum%len(palette)]
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	h := s.health()
	status := 200
	if !h.OK {
		status = 503
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"ok":%t,"last_poll_age_s":%d,"failures":%d,"error":%q}`,
		h.OK, int(time.Since(s.col.Status().LastOK).Seconds()), h.Failures, h.Err)
}
