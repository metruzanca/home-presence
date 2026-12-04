package routines

import (
	"fmt"
	"math"
	"time"

	"home-presence/internal/presence"
	"home-presence/internal/store"
)

// Estimate is a predicted point in time with a plausible range.
type Estimate struct {
	At   time.Time
	Low  time.Time
	High time.Time
	// ExpectedLow and ExpectedHigh preserve the original prediction window
	// after At/Low/High adapt to a late return.
	ExpectedLow  time.Time
	ExpectedHigh time.Time
	Basis        string
	Confidence   string
	Support      int
}

// ProbPoint is one point on the next-hours home probability curve.
type ProbPoint struct {
	At time.Time
	P  float64
}

// Result is the full prediction for one person.
type Result struct {
	PersonID  int64
	State     string // home, away, unknown
	Since     time.Time
	AwayFor   time.Duration
	Return    *Estimate
	NextLeave *Estimate
	HomeProb  []ProbPoint
	DayType   string
	Marker    string
	Learning  bool
	Note      string
}

// Predict returns the current state and the relevant forecast for a person.
func (e *Engine) Predict(personID int64, now time.Time) (*Result, error) {
	model, err := e.Model(personID)
	if err != nil {
		return nil, err
	}
	res := &Result{PersonID: personID, Learning: model.Learning}
	marker, marked := model.MarkerFor(now, e.loc)
	if marked {
		res.Marker = marker
		res.DayType = marker
	}

	intervals, err := e.st.PersonIntervals(personID, now.Add(-90*24*time.Hour), now)
	if err != nil {
		return nil, err
	}
	home, since, known := presence.Current(intervals, now)
	if !known {
		res.State = "unknown"
		res.Note = "no presence phone enabled"
		return res, nil
	}
	res.Since = since
	if home {
		res.State = "home"
		if marked {
			res.Note = marker + ", no departure forecast"
		} else {
			res.NextLeave = e.nextLeave(model, now)
		}
	} else {
		res.State = "away"
		res.AwayFor = now.Sub(since)
		if marked {
			res.Note = marker + ", no return forecast"
		} else {
			res.Return = e.returnEstimate(model, since, now)
			if res.Return == nil {
				leaveDay := midnight(since.In(e.loc), e.loc)
				if label, ok := model.MarkerFor(leaveDay, e.loc); ok {
					res.Note = label + " on the departure day, no return forecast"
				} else {
					res.Note = "not enough history to predict a return"
				}
			}
		}
	}
	if !marked {
		if dt := e.typeFor(model, now); dt != nil {
			res.DayType = dt.Name
		}
	}
	if model.TotalDays > 0 {
		res.HomeProb = e.homeProb(model, now, 12*time.Hour)
	}
	return res, nil
}

func (e *Engine) typeFor(model *PersonModel, day time.Time) *DayType {
	if model == nil || model.Keys <= 0 {
		return nil
	}
	k := keyFor(model.CycleAnchor, day, model.CycleWeeks, e.loc)
	if k < 0 || k >= len(model.KeyType) {
		return nil
	}
	idx := model.KeyType[k]
	if idx < 0 || idx >= len(model.Types) {
		return nil
	}
	return &model.Types[idx]
}

func (e *Engine) returnEstimate(model *PersonModel, leave, now time.Time) *Estimate {
	leaveDay := midnight(leave.In(e.loc), e.loc)
	if _, ok := model.MarkerFor(leaveDay, e.loc); ok {
		return nil
	}
	dt := e.typeFor(model, leaveDay)
	if dt == nil || len(dt.Blocks) == 0 {
		return nil
	}
	leaveMin := leave.In(e.loc).Sub(leaveDay).Minutes()
	key := keyFor(model.CycleAnchor, leaveDay, model.CycleWeeks, e.loc)

	block := closestBlock(dt.Blocks, leaveMin, 150)
	var dep, ret []Event
	if block != nil {
		dep, ret = block.Departures, block.Returns
	}
	if len(ret) < 3 {
		dep, ret = allEvents(dt)
	}
	if len(ret) == 0 {
		return nil
	}

	// Prefer the same cycle key when there is enough of it. A Friday that ends
	// an hour early should not be diluted by the rest of the week.
	if d, r := filterByKey(dep, ret, key, model, e.loc); len(r) >= 3 {
		dep, ret = d, r
	}
	medDep := weightedMedian(dep)
	candDep, candRet := dep, ret
	if !math.IsNaN(medDep) {
		if d, r := filterByDeparture(dep, ret, leaveMin, 90); len(r) >= 3 {
			candDep, candRet = d, r
		}
	}

	retMed := weightedMedian(candRet)
	durMed := weightedMedian(durations(candDep, candRet))
	if math.IsNaN(retMed) {
		return nil
	}

	fromTOD := leaveDay.Add(minutesToDur(retMed))
	fromDur := fromTOD
	blend := 1.0
	if !math.IsNaN(durMed) {
		fromDur = leave.Add(minutesToDur(durMed))
		blend = 0.5
	}
	if math.IsNaN(medDep) || circularDistance(leaveMin, medDep) > 60 {
		// Left far from the usual time: trust the elapsed-duration model.
		blend = 0.2
	}
	at := blendTimes(fromTOD, fromDur, blend)

	low := leaveDay.Add(minutesToDur(weightedQuantile(candRet, 0.20)))
	high := leaveDay.Add(minutesToDur(weightedQuantile(candRet, 0.80)))
	expectedLow, expectedHigh := low, high

	basis := fmt.Sprintf("typical %s return", dt.Name)
	late := now.After(high)
	if late {
		at = leaveDay.Add(minutesToDur(weightedQuantile(candRet, 0.90)))
		if at.Before(now.Add(10 * time.Minute)) {
			at = now.Add(15 * time.Minute)
		}
		low = now
		high = at.Add(45 * time.Minute)
		basis = "running late, adjusted from later returns"
	}
	if at.Before(now.Add(2 * time.Minute)) {
		at = now.Add(5 * time.Minute)
	}
	if low.Before(now) {
		low = now
	}
	if high.Before(at) {
		high = at.Add(20 * time.Minute)
	}

	mad := weightedMAD(candRet, retMed)
	support := len(candRet)
	conf := confidence(support, mad)
	if model.Learning {
		conf = "low"
	}
	if now.Sub(leave) > 30*time.Hour {
		conf = "low"
		basis = "absence longer than usual"
	}

	return &Estimate{
		At:           at,
		Low:          low,
		High:         high,
		ExpectedLow:  expectedLow,
		ExpectedHigh: expectedHigh,
		Basis:        basis,
		Confidence:   conf,
		Support:      support,
	}
}

func confidence(support int, mad float64) string {
	switch {
	case support >= 6 && !math.IsNaN(mad) && mad <= 15:
		return "high"
	case support >= 3 && !math.IsNaN(mad) && mad <= 35:
		return "medium"
	default:
		return "low"
	}
}

func (e *Engine) nextLeave(model *PersonModel, now time.Time) *Estimate {
	for d := 0; d < 7*model.CycleWeeks; d++ {
		day := midnight(now.In(e.loc).AddDate(0, 0, d), e.loc)
		if _, ok := model.MarkerFor(day, e.loc); ok {
			continue
		}
		dt := e.typeFor(model, day)
		if dt == nil {
			continue
		}
		key := keyFor(model.CycleAnchor, day, model.CycleWeeks, e.loc)
		var best *Estimate
		for i := range dt.Blocks {
			b := &dt.Blocks[i]
			dep := b.Departures
			if kd := filterEventsByKey(dep, key, model, e.loc); len(kd) >= 3 {
				dep = kd
			}
			med := weightedMedian(dep)
			if math.IsNaN(med) {
				med = b.StartMin
			}
			at := day.Add(minutesToDur(med))
			if at.Before(now.Add(5 * time.Minute)) {
				continue
			}
			lowM := weightedQuantile(dep, 0.20)
			highM := weightedQuantile(dep, 0.80)
			if math.IsNaN(lowM) {
				lowM = med - 20
			}
			if math.IsNaN(highM) {
				highM = med + 20
			}
			low := day.Add(minutesToDur(lowM))
			high := day.Add(minutesToDur(highM))
			if low.After(at) {
				low = at.Add(-20 * time.Minute)
			}
			if high.Before(at) {
				high = at.Add(20 * time.Minute)
			}
			conf := confidence(len(dep), weightedMAD(dep, med))
			if model.Learning {
				conf = "low"
			}
			if best == nil || at.Before(best.At) {
				best = &Estimate{
					At: at, Low: low, High: high,
					Basis:      fmt.Sprintf("usual %s departure", dt.Name),
					Confidence: conf, Support: len(dep),
				}
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}

func (e *Engine) homeProb(model *PersonModel, now time.Time, horizon time.Duration) []ProbPoint {
	const step = 15 * time.Minute
	var out []ProbPoint
	for t := now; t.Before(now.Add(horizon)); t = t.Add(step) {
		local := t.In(e.loc)
		if _, ok := model.MarkerFor(local, e.loc); ok {
			out = append(out, ProbPoint{At: t, P: 0.5})
			continue
		}
		key := keyFor(model.CycleAnchor, local, model.CycleWeeks, e.loc)
		var curve [Bins]float64
		if key >= 0 && key < len(model.Days) && model.Days[key].Samples > 0 {
			curve = model.Days[key].Curve
		} else if dt := e.typeFor(model, local); dt != nil {
			curve = dt.Curve
		}
		bin := (local.Hour()*60 + local.Minute()) / BinMinutes
		if bin >= Bins {
			bin = Bins - 1
		}
		out = append(out, ProbPoint{At: t, P: curve[bin]})
	}
	return out
}

// RecordAwayPrediction stores a prediction when someone leaves, so accuracy can
// be measured when they come back. Repeated calls within two hours are ignored.
func (e *Engine) RecordAwayPrediction(personID int64, now time.Time) error {
	recent, err := e.st.RecentPredictions(personID, 1)
	if err == nil && len(recent) == 1 && recent[0].ResolvedAt == nil && now.Sub(recent[0].MadeAt) < 2*time.Hour {
		return nil
	}
	res, err := e.Predict(personID, now)
	if err != nil {
		return err
	}
	if res.Return == nil {
		return nil
	}
	_, err = e.st.SavePrediction(store.Prediction{
		PersonID:   personID,
		MadeAt:     now,
		ForAt:      res.Return.At,
		LowAt:      res.Return.Low,
		HighAt:     res.Return.High,
		Confidence: res.Return.Confidence,
		Basis:      res.Return.Basis,
		Support:    res.Return.Support,
	})
	return err
}

// ResolveReturn scores the open prediction against the observed return.
func (e *Engine) ResolveReturn(personID int64, at time.Time) error {
	if err := e.st.ResolvePrediction(personID, at); err != nil {
		return err
	}
	e.Invalidate(personID)
	return nil
}

func closestBlock(blocks []Block, min, tol float64) *Block {
	var best *Block
	bestD := tol
	for i := range blocks {
		d := circularDistance(min, blocks[i].StartMin)
		if d <= bestD {
			bestD = d
			best = &blocks[i]
		}
	}
	return best
}

func allEvents(dt *DayType) (dep, ret []Event) {
	for _, b := range dt.Blocks {
		dep = append(dep, b.Departures...)
		ret = append(ret, b.Returns...)
	}
	return dep, ret
}

func filterByKey(dep, ret []Event, key int, model *PersonModel, loc *time.Location) ([]Event, []Event) {
	var d, r []Event
	for i := range dep {
		if i >= len(ret) {
			break
		}
		if keyFor(model.CycleAnchor, dep[i].Date, model.CycleWeeks, loc) == key {
			d = append(d, dep[i])
			r = append(r, ret[i])
		}
	}
	return d, r
}

func filterEventsByKey(events []Event, key int, model *PersonModel, loc *time.Location) []Event {
	var out []Event
	for _, e := range events {
		if keyFor(model.CycleAnchor, e.Date, model.CycleWeeks, loc) == key {
			out = append(out, e)
		}
	}
	return out
}

func filterByDeparture(dep, ret []Event, target, tol float64) ([]Event, []Event) {
	var d, r []Event
	for i := range dep {
		if i >= len(ret) {
			break
		}
		if circularDistance(dep[i].Min, target) <= tol {
			d = append(d, dep[i])
			r = append(r, ret[i])
		}
	}
	return d, r
}

func blendTimes(a, b time.Time, weightA float64) time.Time {
	sec := float64(a.Unix())*weightA + float64(b.Unix())*(1-weightA)
	return time.Unix(int64(sec), 0)
}

func minutesToDur(m float64) time.Duration {
	return time.Duration(m * float64(time.Minute))
}

// MinutesLabel formats minutes after midnight as a clock time, wrapping at 24h.
func MinutesLabel(m float64) string {
	if math.IsNaN(m) {
		return "-"
	}
	total := int(math.Round(m)) % DayMinutes
	if total < 0 {
		total += DayMinutes
	}
	return fmt.Sprintf("%02d:%02d", total/60, total%60)
}
