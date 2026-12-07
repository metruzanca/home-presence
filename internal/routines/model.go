// Package routines learns weekly or multi-week presence patterns and predicts
// returns. Presence is modelled per cycle key: week parity plus weekday.
package routines

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"home-presence/internal/presence"
	"home-presence/internal/store"
)

// Bins and bin width for the daily presence curve.
const (
	Bins       = 288
	BinMinutes = 5
	DayMinutes = 1440
)

// ModelWindow is how much history is considered. Sixteen weeks gives eight
// samples per key for a two-week cycle.
const ModelWindow = 112 * 24 * time.Hour

// HalfLifeWeeks controls how fast older weeks decay.
const HalfLifeWeeks = 3.0

// MaxSamplesPerKey is how many occurrences of a weekday/parity are averaged.
const MaxSamplesPerKey = 8

var weekdayNames = [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

// Monday-first display order.
var weekdayOrder = []int{1, 2, 3, 4, 5, 6, 0}

// Engine caches per-person models.
type Engine struct {
	st         *store.Store
	loc        *time.Location
	minEpisode time.Duration

	mu    sync.Mutex
	cache map[int64]cached
}

type cached struct {
	at    time.Time
	model *PersonModel
}

// New builds an engine.
func New(st *store.Store, loc *time.Location, minEpisode time.Duration) *Engine {
	return &Engine{st: st, loc: loc, minEpisode: minEpisode, cache: make(map[int64]cached)}
}

// Invalidate drops a person's cached model.
func (e *Engine) Invalidate(personID int64) {
	e.mu.Lock()
	delete(e.cache, personID)
	e.mu.Unlock()
}

// Event is one observed departure or return, weighted by recency.
type Event struct {
	Min    float64 // minutes from local midnight of the episode's leave day
	Weight float64
	Date   time.Time
}

// Block is one typical away span within a day type.
type Block struct {
	StartMin    float64
	EndMin      float64
	Departures  []Event
	Returns     []Event
	SupportDays int
}

// DayType groups cycle keys that look alike.
type DayType struct {
	Name     string
	Keys     []int
	Curve    [Bins]float64
	AwayFrac float64
	Blocks   []Block
	Samples  int
}

// DayModel is the learned curve for one cycle key.
type DayModel struct {
	Key      int
	Weekday  int
	Week     int
	Samples  int
	Curve    [Bins]float64
	AwayFrac float64
}

// Today is the presence recorded so far on the current local day. It is for
// display only: the learned curves that drive forecasts still use complete
// days, so a day in progress cannot bias them.
type Today struct {
	Key    int
	Curve  [Bins]float64
	Start  float64 // minutes after local midnight when today's recording begins
	Until  float64 // minutes after local midnight that have been recorded
	Active bool
}

// PersonModel is everything learned about one person.
type PersonModel struct {
	PersonID           int64
	GeneratedAt        time.Time
	CycleWeeks         int
	CycleMode          string
	CycleAnchor        time.Time
	DetectedWeeks      int
	DetectedConfidence string
	Keys               int
	Days               []DayModel
	Types              []DayType
	KeyType            []int
	TotalDays          int
	Markers            []store.DayMarker
	Learning           bool
	Today              Today
}

// Model returns the cached or freshly computed model for a person.
func (e *Engine) Model(personID int64) (*PersonModel, error) {
	e.mu.Lock()
	if c, ok := e.cache[personID]; ok && time.Since(c.at) < 2*time.Minute {
		e.mu.Unlock()
		return c.model, nil
	}
	e.mu.Unlock()

	m, err := e.build(personID, time.Now())
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	e.cache[personID] = cached{at: time.Now(), model: m}
	e.mu.Unlock()
	return m, nil
}

// daySample is one observed local day at 1-minute resolution.
type daySample struct {
	Date    time.Time
	Weekday int
	Home    []bool
	Weight  float64
}

func (e *Engine) build(personID int64, now time.Time) (*PersonModel, error) {
	person := e.person(personID)
	cycleMode := person.CycleMode
	if cycleMode == "" {
		cycleMode = "auto"
	}
	anchor := e.anchor(person)

	from := now.Add(-ModelWindow)
	intervals, err := e.st.PersonIntervals(personID, from, now)
	if err != nil {
		return nil, err
	}
	markers, err := e.st.DayMarkers(personID)
	if err != nil {
		return nil, err
	}
	days := e.daySamples(intervals, now)
	// One-off markers are exact dates, so they can be removed before cycle
	// detection. Scheduled markers are matched by cycle key, which is only
	// known after the cycle length is chosen.
	days = filterOneOffDays(days, markers, e.loc)
	if len(days) == 0 {
		m := e.emptyModel(personID, now, person, cycleMode, anchor, intervals)
		m.Markers = markers
		return m, nil
	}
	intervals = clipIntervals(intervals, from, now)
	episodes := presence.Episodes(intervals)

	detected, confidence := detectCycle(days, anchor, e.loc)
	effective := 1
	switch cycleMode {
	case "off":
		detected, confidence = 1, "off"
	case "manual":
		effective = clampCycle(person.CycleWeeks)
		detected, confidence = effective, "manual"
	default:
		if confidence == "high" || confidence == "medium" {
			effective = detected
		}
	}
	if effective < 1 {
		effective = 1
	}
	if detected != person.DetectedCycleWeeks || confidence != person.DetectedConfidence {
		_ = e.st.SetDetectedCycle(personID, detected, confidence, now)
	}

	days = filterScheduledDays(days, markers, anchor, effective, e.loc)
	if len(days) == 0 {
		m := e.emptyModel(personID, now, person, cycleMode, anchor, intervals)
		m.Markers = markers
		return m, nil
	}
	episodes = filterMarkedEpisodes(episodes, markers, anchor, effective, e.loc)

	keys := 7 * effective
	m := &PersonModel{
		PersonID: personID, GeneratedAt: now, CycleWeeks: effective, CycleMode: cycleMode,
		CycleAnchor: anchor, DetectedWeeks: detected, DetectedConfidence: confidence,
		Keys: keys, Days: make([]DayModel, keys), KeyType: make([]int, keys),
		TotalDays: len(days), Markers: markers,
	}
	for k := 0; k < keys; k++ {
		m.KeyType[k] = -1
	}
	m.Today = e.todaySample(intervals, now, anchor, effective)

	grouped := e.groupSamples(days, anchor, effective)
	for k := 0; k < keys; k++ {
		d := &m.Days[k]
		d.Key = k
		d.Weekday = k % 7
		d.Week = k / 7
		total := 0.0
		for _, s := range grouped[k] {
			d.Samples++
			d.Curve = addCurve(d.Curve, binCurve(s.Home), s.Weight)
			total += s.Weight
		}
		if total > 0 {
			for i := range d.Curve {
				d.Curve[i] /= total
			}
		}
		d.Curve = smooth(d.Curve)
		d.AwayFrac = awayFraction(d.Curve)
	}

	learnDays := 10
	if effective > 1 {
		if d := 7 * effective * 3; d > learnDays {
			learnDays = d
		}
	}
	m.Learning = len(days) < learnDays

	m.Types, m.KeyType = e.buildTypes(m.Days, episodes, now, anchor, effective)
	return m, nil
}

func (e *Engine) emptyModel(personID int64, now time.Time, person store.Person, mode string, anchor time.Time, intervals []store.Interval) *PersonModel {
	cycle, detected, confidence := 1, 1, "low"
	switch mode {
	case "manual":
		cycle = clampCycle(person.CycleWeeks)
		detected, confidence = cycle, "manual"
	case "off":
		detected, confidence = 1, "off"
	}
	keys := 7 * cycle
	m := &PersonModel{
		PersonID: personID, GeneratedAt: now, CycleWeeks: cycle, CycleMode: mode,
		CycleAnchor: anchor, DetectedWeeks: detected, DetectedConfidence: confidence,
		Keys: keys, Days: make([]DayModel, keys), KeyType: make([]int, keys), Learning: true,
	}
	for i := range m.KeyType {
		m.KeyType[i] = -1
	}
	m.Today = e.todaySample(intervals, now, anchor, cycle)
	return m
}

// todaySample bins the recorded part of the current local day. Intervals are
// capped at now, and an open interval means the current state continues to
// now, so the curve only describes what has actually been observed.
func (e *Engine) todaySample(intervals []store.Interval, now time.Time, anchor time.Time, cycle int) Today {
	day := midnight(now, e.loc)
	minutes := int(now.Sub(day) / time.Minute)
	if minutes <= 0 {
		return Today{}
	}
	if minutes > DayMinutes {
		minutes = DayMinutes
	}
	home := make([]bool, minutes)
	first := float64(minutes)
	touched := false
	for _, iv := range intervals {
		if iv.Start.After(now) || (!iv.End.IsZero() && !iv.End.After(day)) {
			continue
		}
		touched = true
		start := iv.Start
		if start.Before(day) {
			start = day
		}
		if start.Before(now) {
			if offset := start.Sub(day).Minutes(); offset < first {
				first = offset
			}
		}
		if !iv.State {
			continue
		}
		end := iv.End
		if end.IsZero() || end.After(now) {
			end = now
		}
		if !end.After(start) {
			continue
		}
		for m := int(start.Sub(day) / time.Minute); m < int(end.Sub(day)/time.Minute); m++ {
			if m >= 0 && m < minutes {
				home[m] = true
			}
		}
	}
	if !touched {
		return Today{}
	}
	return Today{
		Key:    keyFor(anchor, day, cycle, e.loc),
		Curve:  binCurve(home),
		Start:  first,
		Until:  float64(minutes),
		Active: true,
	}
}

func (e *Engine) person(id int64) store.Person {
	people, err := e.st.People()
	if err == nil {
		for _, p := range people {
			if p.ID == id {
				return p
			}
		}
	}
	return store.Person{ID: id, CycleMode: "auto", CycleWeeks: 1}
}

func (e *Engine) anchor(p store.Person) time.Time {
	if !p.CycleAnchor.IsZero() {
		return mondayOf(p.CycleAnchor.In(e.loc), e.loc)
	}
	// A stable Monday so parity is deterministic even without a display anchor.
	return time.Date(2000, 1, 3, 0, 0, 0, 0, e.loc)
}

func clampCycle(n int) int {
	if n < 1 {
		return 1
	}
	if n > 4 {
		return 4
	}
	return n
}

// daySamples builds one entry per complete local day in the window.
func (e *Engine) daySamples(intervals []store.Interval, now time.Time) []daySample {
	today := midnight(now, e.loc)
	first := midnight(now.Add(-ModelWindow), e.loc)
	if len(intervals) == 0 {
		return nil
	}
	dataStart := midnight(intervals[0].Start.In(e.loc), e.loc).AddDate(0, 0, 1)
	if dataStart.After(first) {
		first = dataStart
	}
	var out []daySample
	for d := first; d.Before(today); d = d.AddDate(0, 0, 1) {
		home := make([]bool, DayMinutes)
		dayEnd := d.AddDate(0, 0, 1)
		for _, iv := range intervals {
			if !iv.State {
				continue
			}
			start := iv.Start
			if start.Before(d) {
				start = d
			}
			end := iv.End
			if end.IsZero() || end.After(dayEnd) {
				end = dayEnd
			}
			if !end.After(start) {
				continue
			}
			for m := int(start.Sub(d).Minutes()); m < int(end.Sub(d).Minutes()); m++ {
				if m >= 0 && m < DayMinutes {
					home[m] = true
				}
			}
		}
		ageWeeks := now.Sub(d).Hours() / (24 * 7)
		weight := math.Pow(0.5, ageWeeks/HalfLifeWeeks)
		out = append(out, daySample{Date: d, Weekday: int(d.Weekday()), Home: home, Weight: weight})
	}
	return out
}

func (e *Engine) groupSamples(days []daySample, anchor time.Time, cycle int) map[int][]daySample {
	grouped := make(map[int][]daySample)
	for _, d := range days {
		k := keyFor(anchor, d.Date, cycle, e.loc)
		grouped[k] = append(grouped[k], d)
	}
	for k, list := range grouped {
		if len(list) > MaxSamplesPerKey {
			grouped[k] = list[len(list)-MaxSamplesPerKey:]
		}
	}
	return grouped
}

// markerForDate resolves a day marker for a local date. One-off markers match
// the exact date; scheduled markers match every occurrence of the cycle key
// derived from their date.
func markerForDate(markers []store.DayMarker, date, anchor time.Time, cycle int, loc *time.Location) (string, bool) {
	day := date.In(loc).Format("2006-01-02")
	key := keyFor(anchor, date, cycle, loc)
	for _, m := range markers {
		switch m.Kind {
		case store.DayMarkerOneOff:
			if m.Day == day {
				return m.Kind, true
			}
		case store.DayMarkerScheduled:
			d, err := time.ParseInLocation("2006-01-02", m.Day, loc)
			if err == nil && keyFor(anchor, d, cycle, loc) == key {
				return m.Kind, true
			}
		}
	}
	return "", false
}

// DayMarkerLabel is the user-facing name for a marker kind.
func DayMarkerLabel(kind string) string {
	switch kind {
	case store.DayMarkerScheduled:
		return "Scheduled day off"
	case store.DayMarkerOneOff:
		return "One-off exception"
	default:
		return kind
	}
}

// MarkerFor reports whether a date is marked and returns its display label.
func (m *PersonModel) MarkerFor(date time.Time, loc *time.Location) (string, bool) {
	if m == nil {
		return "", false
	}
	kind, ok := markerForDate(m.Markers, date, m.CycleAnchor, m.CycleWeeks, loc)
	if !ok {
		return "", false
	}
	return DayMarkerLabel(kind), true
}

func filterOneOffDays(days []daySample, markers []store.DayMarker, loc *time.Location) []daySample {
	if len(markers) == 0 {
		return days
	}
	excluded := make(map[string]bool)
	for _, m := range markers {
		if m.Kind == store.DayMarkerOneOff {
			excluded[m.Day] = true
		}
	}
	if len(excluded) == 0 {
		return days
	}
	out := days[:0]
	for _, d := range days {
		if excluded[d.Date.In(loc).Format("2006-01-02")] {
			continue
		}
		out = append(out, d)
	}
	return out
}

func filterScheduledDays(days []daySample, markers []store.DayMarker, anchor time.Time, cycle int, loc *time.Location) []daySample {
	if len(markers) == 0 {
		return days
	}
	excluded := make(map[int]bool)
	for _, m := range markers {
		if m.Kind != store.DayMarkerScheduled {
			continue
		}
		d, err := time.ParseInLocation("2006-01-02", m.Day, loc)
		if err != nil {
			continue
		}
		excluded[keyFor(anchor, d, cycle, loc)] = true
	}
	if len(excluded) == 0 {
		return days
	}
	out := days[:0]
	for _, d := range days {
		if excluded[keyFor(anchor, d.Date, cycle, loc)] {
			continue
		}
		out = append(out, d)
	}
	return out
}

func filterMarkedEpisodes(episodes []presence.Episode, markers []store.DayMarker, anchor time.Time, cycle int, loc *time.Location) []presence.Episode {
	if len(markers) == 0 {
		return episodes
	}
	out := episodes[:0]
	for _, ep := range episodes {
		leaveDay := midnight(ep.Leave.In(loc), loc)
		if _, ok := markerForDate(markers, leaveDay, anchor, cycle, loc); ok {
			continue
		}
		out = append(out, ep)
	}
	return out
}

func (e *Engine) buildTypes(days []DayModel, episodes []presence.Episode, now time.Time, anchor time.Time, cycle int) ([]DayType, []int) {
	keyType := make([]int, len(days))
	for i := range keyType {
		keyType[i] = -1
	}
	type cluster struct {
		keys    []int
		samples int
	}
	var clusters []cluster
	for k := 0; k < len(days); k++ {
		if days[k].Samples > 0 {
			clusters = append(clusters, cluster{keys: []int{k}, samples: days[k].Samples})
		}
	}
	for len(clusters) > 1 {
		bestI, bestJ, bestD := -1, -1, math.MaxFloat64
		for i := 0; i < len(clusters); i++ {
			for j := i + 1; j < len(clusters); j++ {
				d := curveDistance(clusterCurve(clusters[i].keys, days), clusterCurve(clusters[j].keys, days))
				if d < bestD {
					bestI, bestJ, bestD = i, j, d
				}
			}
		}
		// 0.17 splits a one-hour systematic difference (about 0.20 RMSE) while
		// merging half-hour jitter (about 0.14).
		if bestD > 0.17 {
			break
		}
		clusters[bestI].keys = append(clusters[bestI].keys, clusters[bestJ].keys...)
		clusters[bestI].samples += clusters[bestJ].samples
		clusters = append(clusters[:bestJ], clusters[bestJ+1:]...)
	}

	type scored struct {
		keys  []int
		curve [Bins]float64
		away  float64
	}
	var list []scored
	for _, c := range clusters {
		curve := clusterCurve(c.keys, days)
		list = append(list, scored{keys: c.keys, curve: curve, away: awayFraction(curve)})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].away > list[j].away })

	types := make([]DayType, 0, len(list))
	for idx, sc := range list {
		dt := DayType{
			Name:     fmt.Sprintf("%s (%s)", typeName(sc.away), keyLabel(sc.keys, cycle)),
			Keys:     sc.keys,
			Curve:    sc.curve,
			AwayFrac: sc.away,
		}
		dt.Blocks = e.blocks(sc.curve, sc.keys, episodes, now, anchor, cycle)
		for _, k := range sc.keys {
			dt.Samples += days[k].Samples
			keyType[k] = idx
		}
		types = append(types, dt)
	}
	return types, keyType
}

func typeName(awayFrac float64) string {
	switch {
	case awayFrac >= 0.38:
		return "Workday"
	case awayFrac >= 0.12:
		return "Part day"
	default:
		return "Home day"
	}
}

func clusterCurve(keys []int, models []DayModel) [Bins]float64 {
	var out [Bins]float64
	total := 0.0
	for _, k := range keys {
		total += float64(models[k].Samples)
	}
	if total == 0 {
		return out
	}
	for _, k := range keys {
		wt := float64(models[k].Samples) / total
		for i := range out {
			out[i] += models[k].Curve[i] * wt
		}
	}
	return out
}

func curveDistance(a, b [Bins]float64) float64 {
	sum := 0.0
	for i := range a {
		d := a[i] - b[i]
		sum += d * d
	}
	return math.Sqrt(sum / Bins)
}

func (e *Engine) blocks(curve [Bins]float64, keys []int, episodes []presence.Episode, now time.Time, anchor time.Time, cycle int) []Block {
	// Away when P(home) < 0.40, back home when > 0.60. The scan starts at
	// 04:00, when nearly everyone is home, so a block never wraps midnight and
	// cannot be found twice.
	const rot = 48 // 04:00 in 5-minute bins
	var blocks []Block
	seen := map[[2]float64]bool{}
	addBlock := func(startBin, endBin int) {
		if endBin-startBin < 4 {
			return
		}
		b := Block{
			StartMin: float64(((startBin + rot) % Bins) * BinMinutes),
			EndMin:   float64(((endBin + rot) % Bins) * BinMinutes),
		}
		key := [2]float64{b.StartMin, b.EndMin}
		if seen[key] {
			return
		}
		seen[key] = true
		blocks = append(blocks, b)
	}
	away := false
	start := 0
	for i := 0; i < Bins; i++ {
		p := curve[(i+rot)%Bins]
		if !away && p < 0.40 {
			away = true
			start = i
		} else if away && p > 0.60 {
			away = false
			addBlock(start, i)
		}
	}
	if away {
		addBlock(start, Bins)
	}
	if len(blocks) == 0 {
		return nil
	}

	inSet := map[int]bool{}
	for _, k := range keys {
		inSet[k] = true
	}

	// Assign episodes to the closest block.
	for _, ep := range episodes {
		if ep.Open() {
			continue
		}
		if ep.Duration() < e.minEpisode {
			continue
		}
		leaveDay := midnight(ep.Leave.In(e.loc), e.loc)
		if !inSet[keyFor(anchor, leaveDay, cycle, e.loc)] {
			continue
		}
		leaveMin := ep.Leave.In(e.loc).Sub(leaveDay).Minutes()
		returnMin := ep.Return.In(e.loc).Sub(leaveDay).Minutes()
		if returnMin < leaveMin {
			returnMin += DayMinutes
		}
		ageWeeks := now.Sub(ep.Leave).Hours() / (24 * 7)
		w := math.Pow(0.5, ageWeeks/HalfLifeWeeks)

		best := -1
		bestDist := math.MaxFloat64
		for i := range blocks {
			d := circularDistance(leaveMin, blocks[i].StartMin)
			if d < bestDist {
				bestDist = d
				best = i
			}
		}
		if best < 0 || bestDist > 120 {
			continue
		}
		blocks[best].Departures = append(blocks[best].Departures, Event{Min: leaveMin, Weight: w, Date: leaveDay})
		blocks[best].Returns = append(blocks[best].Returns, Event{Min: returnMin, Weight: w, Date: leaveDay})
		blocks[best].SupportDays++
	}
	return blocks
}

func binCurve(home []bool) [Bins]float64 {
	var out [Bins]float64
	for i := 0; i < len(home); i++ {
		out[i/BinMinutes] += boolFloat(home[i]) / BinMinutes
	}
	return out
}

func boolFloat(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func addCurve(dst, src [Bins]float64, w float64) [Bins]float64 {
	for i := range dst {
		dst[i] += src[i] * w
	}
	return dst
}

// smooth applies a circular Gaussian blur so minute-level jitter does not
// create fake transitions.
func smooth(c [Bins]float64) [Bins]float64 {
	const sigma = 2.0
	const radius = 6
	var out [Bins]float64
	var kernel [2*radius + 1]float64
	var sum float64
	for i := -radius; i <= radius; i++ {
		v := math.Exp(-0.5 * float64(i*i) / (sigma * sigma))
		kernel[i+radius] = v
		sum += v
	}
	for i := 0; i < Bins; i++ {
		var acc float64
		for k := -radius; k <= radius; k++ {
			acc += c[((i+k)%Bins+Bins)%Bins] * kernel[k+radius]
		}
		out[i] = acc / sum
	}
	return out
}

func awayFraction(c [Bins]float64) float64 {
	from := 6 * 60 / BinMinutes
	to := 20 * 60 / BinMinutes
	var sum float64
	for i := from; i < to; i++ {
		sum += c[i]
	}
	return 1 - sum/float64(to-from)
}

func midnight(t time.Time, loc *time.Location) time.Time {
	l := t.In(loc)
	return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, loc)
}

func mondayOf(t time.Time, loc *time.Location) time.Time {
	d := midnight(t, loc)
	offset := (int(d.Weekday()) + 6) % 7
	return d.AddDate(0, 0, -offset)
}

func clipIntervals(ivs []store.Interval, from, to time.Time) []store.Interval {
	out := make([]store.Interval, 0, len(ivs))
	for _, iv := range ivs {
		if iv.Start.Before(from) {
			iv.Start = from
		}
		if iv.End.IsZero() {
			iv.End = time.Time{}
		} else if iv.End.After(to) {
			iv.End = to
		}
		out = append(out, iv)
	}
	return out
}

func circularDistance(a, b float64) float64 {
	d := math.Abs(a - b)
	if d > DayMinutes/2 {
		d = DayMinutes - d
	}
	return d
}

// ---- cycle keys and labels ----

func keyFor(anchor, date time.Time, cycle int, loc *time.Location) int {
	if cycle < 1 {
		cycle = 1
	}
	d := date.In(loc)
	days := civilDays(d) - civilDays(anchor.In(loc))
	weeks := floorDiv(days, 7)
	p := weeks % cycle
	if p < 0 {
		p += cycle
	}
	return p*7 + int(d.Weekday())
}

func civilDays(t time.Time) int {
	return int(time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).Unix() / 86400)
}

func floorDiv(a, b int) int {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

func parityPrefix(p, cycle int) string {
	if cycle <= 1 {
		return ""
	}
	if cycle == 2 {
		return string(rune('A'+p)) + " "
	}
	return fmt.Sprintf("W%d ", p+1)
}

// KeyDisplay formats a cycle key for the UI and API.
func KeyDisplay(key, cycle int) string {
	return parityPrefix(key/7, cycle) + weekdayNames[key%7]
}

// KeyForDate returns the cycle key for a date in this model.
func KeyForDate(m *PersonModel, date time.Time, loc *time.Location) int {
	if m == nil {
		return -1
	}
	return keyFor(m.CycleAnchor, date, m.CycleWeeks, loc)
}

func keyLabel(keys []int, cycle int) string {
	if len(keys) == 0 {
		return ""
	}
	inSet := map[int]bool{}
	for _, k := range keys {
		inSet[k] = true
	}
	var parts []string
	for p := 0; p < cycle; p++ {
		for i := 0; i < len(weekdayOrder); {
			if !inSet[p*7+weekdayOrder[i]] {
				i++
				continue
			}
			j := i
			for j+1 < len(weekdayOrder) && inSet[p*7+weekdayOrder[j+1]] {
				j++
			}
			label := parityPrefix(p, cycle) + weekdayNames[weekdayOrder[i]]
			if j > i {
				label += "-" + weekdayNames[weekdayOrder[j]]
			}
			parts = append(parts, label)
			i = j + 1
		}
	}
	return strings.Join(parts, ", ")
}

// ---- cycle detection ----

// detectCycle chooses the smallest cycle length that predicts held-out days
// better than a plain weekly model. Cross-validation is what separates a real
// rotation from a single unusual day: a one-off event cannot explain the
// held-out occurrences of the same cycle key, so it never raises the score.
// The phase is irrelevant: any anchor gives the same grouping up to a label
// permutation.
func detectCycle(days []daySample, anchor time.Time, loc *time.Location) (int, string) {
	if len(days) < 28 {
		return 1, "low"
	}
	base := cycleCVError(days, anchor, 1, loc)
	if base < 1e-6 {
		// Days are essentially identical within each weekday. There is no
		// remaining variation for a longer cycle to explain.
		return 1, "low"
	}
	bestN, bestImp := 1, 0.0
	for n := 2; n <= 4; n++ {
		if len(days) < 3*7*n {
			continue
		}
		err := cycleCVError(days, anchor, n, loc)
		imp := 1 - err/base
		if imp > bestImp+0.05 {
			bestN, bestImp = n, imp
		}
	}
	if bestN == 1 || bestImp < 0.30 {
		return 1, "low"
	}
	confidence := "medium"
	if len(days) >= 4*7*bestN && bestImp >= 0.55 {
		confidence = "high"
	}
	return bestN, confidence
}

// cycleCVError measures how well cycle keys predict days they were not fitted
// on. Occurrences of each key are split by alternating date order, and the mean
// feature vector of one half predicts the other half. A genuine rotation keeps
// the error low; an accidental grouping does not survive the split.
func cycleCVError(days []daySample, anchor time.Time, cycle int, loc *time.Location) float64 {
	groups := make(map[int][]int)
	for i, d := range days {
		k := keyFor(anchor, d.Date, cycle, loc)
		groups[k] = append(groups[k], i)
	}
	var sum float64
	var count int
	for _, idxs := range groups {
		if len(idxs) < 2 {
			continue
		}
		sort.Slice(idxs, func(a, b int) bool { return days[idxs[a]].Date.Before(days[idxs[b]].Date) })
		for parity := 0; parity < 2; parity++ {
			var mean [4]float64
			fitted := 0
			for j, i := range idxs {
				if j%2 != parity {
					continue
				}
				f := dayFeature(days[i].Home)
				for c := range mean {
					mean[c] += f[c]
				}
				fitted++
			}
			if fitted == 0 {
				continue
			}
			for c := range mean {
				mean[c] /= float64(fitted)
			}
			for j, i := range idxs {
				if j%2 == parity {
					continue
				}
				f := dayFeature(days[i].Home)
				var sq float64
				for c := range mean {
					d := f[c] - mean[c]
					sq += d * d
				}
				sum += sq / float64(len(mean))
				count++
			}
		}
	}
	if count == 0 {
		return 0
	}
	return sum / float64(count)
}

// dayFeature summarizes one day for cycle detection.
func dayFeature(home []bool) [4]float64 {
	var awayAll, awayDay int
	first, last := -1, -1
	for i, h := range home {
		if h {
			continue
		}
		awayAll++
		if i >= 360 && i < 1200 {
			awayDay++
		}
		if first < 0 {
			first = i
		}
		last = i
	}
	firstLeave, lastReturn := 1.0, 1.0
	if first >= 0 {
		firstLeave = float64(first) / DayMinutes
		lastReturn = float64(last+1) / DayMinutes
	}
	return [4]float64{
		float64(awayDay) / 840,
		float64(awayAll) / DayMinutes,
		firstLeave,
		lastReturn,
	}
}

// ---- weighted statistics ----

type weightedValue struct {
	V float64
	W float64
}

func weightedMedian(vals []Event) float64 {
	if len(vals) == 0 {
		return math.NaN()
	}
	tmp := make([]weightedValue, len(vals))
	for i, v := range vals {
		tmp[i] = weightedValue{V: v.Min, W: v.Weight}
	}
	sort.Slice(tmp, func(i, j int) bool { return tmp[i].V < tmp[j].V })
	var total float64
	for _, v := range tmp {
		total += v.W
	}
	var acc float64
	for _, v := range tmp {
		acc += v.W
		if acc >= total/2 {
			return v.V
		}
	}
	return tmp[len(tmp)-1].V
}

func weightedQuantile(vals []Event, q float64) float64 {
	if len(vals) == 0 {
		return math.NaN()
	}
	tmp := make([]weightedValue, len(vals))
	for i, v := range vals {
		tmp[i] = weightedValue{V: v.Min, W: v.Weight}
	}
	sort.Slice(tmp, func(i, j int) bool { return tmp[i].V < tmp[j].V })
	var total float64
	for _, v := range tmp {
		total += v.W
	}
	target := total * q
	var acc float64
	for _, v := range tmp {
		acc += v.W
		if acc >= target {
			return v.V
		}
	}
	return tmp[len(tmp)-1].V
}

func weightedMAD(vals []Event, med float64) float64 {
	if len(vals) == 0 || math.IsNaN(med) {
		return math.NaN()
	}
	tmp := make([]Event, len(vals))
	for i, v := range vals {
		tmp[i] = Event{Min: math.Abs(v.Min - med), Weight: v.Weight}
	}
	return weightedMedian(tmp)
}

// durations converts return events to away durations given paired departures.
func durations(dep, ret []Event) []Event {
	out := make([]Event, 0, len(dep))
	for i := range dep {
		if i >= len(ret) {
			break
		}
		out = append(out, Event{Min: ret[i].Min - dep[i].Min, Weight: dep[i].Weight, Date: dep[i].Date})
	}
	return out
}
