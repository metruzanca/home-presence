// Package routines learns weekly presence patterns and predicts returns.
//
// The model works on a smoothed "probability home" curve per weekday. Days
// without an absence never contribute a departure to the timing estimates, so
// a day off cannot drag the learned departure time. Times are summarized with a
// weighted median and MAD, so a single late day is ignored, while a persistent
// change gradually takes over because older weeks decay.
package routines

import (
	"fmt"
	"math"
	"sort"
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

var weekdayNames = [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

// ModelWindow is how much history is considered.
const ModelWindow = 84 * 24 * time.Hour

// HalfLifeWeeks controls how fast older weeks decay.
const HalfLifeWeeks = 3.0

// MaxSamplesPerWeekday is how many occurrences of a weekday are averaged.
const MaxSamplesPerWeekday = 8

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

// DayType groups weekdays that look alike.
type DayType struct {
	Name     string
	Weekdays []int
	Curve    [Bins]float64
	AwayFrac float64
	Blocks   []Block
	Samples  int
}

// DayModel is the learned curve for one weekday.
type DayModel struct {
	Weekday  int
	Samples  int
	Curve    [Bins]float64
	AwayFrac float64
}

// PersonModel is everything learned about one person.
type PersonModel struct {
	PersonID    int64
	GeneratedAt time.Time
	Days        [7]DayModel
	Types       []DayType
	WeekdayType [7]int
	TotalDays   int
	Learning    bool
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
	from := now.Add(-ModelWindow)
	to := now
	intervals, err := e.st.PersonIntervals(personID, from, to)
	if err != nil {
		return nil, err
	}
	if len(intervals) == 0 {
		m := &PersonModel{PersonID: personID, GeneratedAt: now, Learning: true}
		for w := 0; w < 7; w++ {
			m.WeekdayType[w] = -1
		}
		return m, nil
	}
	intervals = clipIntervals(intervals, from, to)
	episodes := presence.Episodes(intervals)

	samples := e.samples(intervals, now)
	m := &PersonModel{PersonID: personID, GeneratedAt: now, TotalDays: len(samples)}
	m.Learning = len(samples) < 10
	for w := 0; w < 7; w++ {
		m.WeekdayType[w] = -1
	}

	// Per-weekday weighted curves.
	for _, s := range samples {
		d := &m.Days[s.Weekday]
		d.Samples++
		d.Curve = addCurve(d.Curve, binCurve(s.Home), s.Weight)
	}
	for w := 0; w < 7; w++ {
		d := &m.Days[w]
		if d.Samples == 0 {
			continue
		}
		// addCurve accumulated weighted sums; divide by total weight.
		total := 0.0
		for _, s := range samples {
			if s.Weekday == w {
				total += s.Weight
			}
		}
		if total > 0 {
			for i := range d.Curve {
				d.Curve[i] /= total
			}
		}
		d.Curve = smooth(d.Curve)
		d.AwayFrac = awayFraction(d.Curve)
	}

	m.Types, m.WeekdayType = e.buildTypes(m.Days, episodes, now)
	return m, nil
}

// samples builds one entry per complete local day, most recent last.
func (e *Engine) samples(intervals []store.Interval, now time.Time) []daySample {
	today := midnight(now, e.loc)
	first := midnight(now.Add(-ModelWindow), e.loc)

	// Only model days after the first observed interval. Days before the
	// person was tracked have no data and must not look like full days away.
	if len(intervals) == 0 {
		return nil
	}
	dataStart := intervals[0].Start.In(e.loc)
	first = midnight(dataStart, e.loc).AddDate(0, 0, 1)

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

	// Keep only the most recent N occurrences of each weekday.
	byWeekday := make(map[int][]daySample)
	for _, s := range out {
		byWeekday[s.Weekday] = append(byWeekday[s.Weekday], s)
	}
	var kept []daySample
	for _, list := range byWeekday {
		if len(list) > MaxSamplesPerWeekday {
			list = list[len(list)-MaxSamplesPerWeekday:]
		}
		kept = append(kept, list...)
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].Date.Before(kept[j].Date) })
	return kept
}

func (e *Engine) buildTypes(days [7]DayModel, episodes []presence.Episode, now time.Time) ([]DayType, [7]int) {
	var weekdayType [7]int
	// Agglomerative clustering over weekday curves.
	type cluster struct {
		days    []int
		samples int
	}
	var clusters []cluster
	for w := 0; w < 7; w++ {
		if days[w].Samples > 0 {
			clusters = append(clusters, cluster{days: []int{w}, samples: days[w].Samples})
		}
	}
	for len(clusters) > 1 {
		bestI, bestJ, bestD := -1, -1, math.MaxFloat64
		for i := 0; i < len(clusters); i++ {
			for j := i + 1; j < len(clusters); j++ {
				d := curveDistance(clusterCurve(clusters[i].days, days), clusterCurve(clusters[j].days, days))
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
		clusters[bestI].days = append(clusters[bestI].days, clusters[bestJ].days...)
		clusters[bestI].samples += clusters[bestJ].samples
		clusters = append(clusters[:bestJ], clusters[bestJ+1:]...)
	}

	// Orient types by how much of the day is spent away.
	type scored struct {
		days  []int
		curve [Bins]float64
		away  float64
	}
	var list []scored
	for _, c := range clusters {
		curve := clusterCurve(c.days, days)
		list = append(list, scored{days: c.days, curve: curve, away: awayFraction(curve)})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].away > list[j].away })

	types := make([]DayType, 0, len(list))
	for idx, sc := range list {
		dt := DayType{
			Name:     fmt.Sprintf("%s (%s)", typeName(sc.away), weekdaysLabel(sc.days)),
			Weekdays: sc.days,
			Curve:    sc.curve,
			AwayFrac: sc.away,
		}
		dt.Blocks = e.blocks(sc.curve, sc.days, episodes, now)
		for _, w := range sc.days {
			dt.Samples += days[w].Samples
			weekdayType[w] = idx
		}
		types = append(types, dt)
	}
	return types, weekdayType
}

func weekdaysLabel(days []int) string {
	ordered := make([]int, 0, len(days))
	for _, d := range []int{1, 2, 3, 4, 5, 6, 0} {
		for _, have := range days {
			if have == d {
				ordered = append(ordered, d)
			}
		}
	}
	if len(ordered) == 0 {
		return ""
	}
	// Collapse consecutive runs: Mon, Tue, Wed, Thu -> Mon-Thu.
	var parts []string
	for i := 0; i < len(ordered); {
		j := i
		for j+1 < len(ordered) && isNextWeekday(ordered[j], ordered[j+1]) {
			j++
		}
		if j-i >= 2 {
			parts = append(parts, weekdayNames[ordered[i]]+"-"+weekdayNames[ordered[j]])
		} else {
			for k := i; k <= j; k++ {
				parts = append(parts, weekdayNames[ordered[k]])
			}
		}
		i = j + 1
	}
	out := parts[0]
	for _, p := range parts[1:] {
		out += ", " + p
	}
	return out
}

func isNextWeekday(a, b int) bool {
	// Order used by weekdaysLabel: Mon..Sat, Sun is last.
	if a == 6 && b == 0 {
		return true
	}
	return b == a+1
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

func clusterCurve(days []int, models [7]DayModel) [Bins]float64 {
	var out [Bins]float64
	total := 0.0
	for _, w := range days {
		total += float64(models[w].Samples)
	}
	if total == 0 {
		return out
	}
	for _, w := range days {
		wt := float64(models[w].Samples) / total
		for i := range out {
			out[i] += models[w].Curve[i] * wt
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

func (e *Engine) blocks(curve [Bins]float64, weekdays []int, episodes []presence.Episode, now time.Time) []Block {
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
	for _, w := range weekdays {
		inSet[w] = true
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
		if !inSet[int(leaveDay.Weekday())] {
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

func clipIntervals(ivs []store.Interval, from, to time.Time) []store.Interval {
	out := make([]store.Interval, 0, len(ivs))
	for _, iv := range ivs {
		if iv.Start.Before(from) {
			iv.Start = from
		}
		if iv.End.IsZero() || iv.End.After(to) {
			if iv.End.IsZero() {
				iv.End = time.Time{}
			} else {
				iv.End = to
			}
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
