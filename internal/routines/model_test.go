package routines

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	"home-presence/internal/store"
)

func testStore(t *testing.T) (*store.Store, *time.Location) {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, loc
}

func at(day time.Time, minutes float64) time.Time {
	return day.Add(time.Duration(minutes * float64(time.Minute)))
}

// seedWorkHistory creates eight weeks of a 08:00-17:30 weekday routine with one
// day off and one late return, plus a Saturday errand.
func seedWorkHistory(t *testing.T, st *store.Store, loc *time.Location, now time.Time) int64 {
	t.Helper()
	p, err := st.CreatePerson("Test", "test", "#000")
	if err != nil {
		t.Fatal(err)
	}
	today := midnight(now.In(loc), loc)
	dayOff := today.AddDate(0, 0, -25)
	lateDay := today.AddDate(0, 0, -17)

	var ivs []store.Interval
	for d := today.AddDate(0, 0, -56); d.Before(today); d = d.AddDate(0, 0, 1) {
		day := d
		home := func(from, to float64) store.Interval {
			return store.Interval{Start: at(day, from), End: at(day, to), State: true}
		}
		away := func(from, to float64) store.Interval {
			return store.Interval{Start: at(day, from), End: at(day, to), State: false}
		}
		switch day.Weekday() {
		case time.Saturday:
			ivs = append(ivs, home(0, 600), away(600, 720), home(720, 1440))
		case time.Sunday:
			ivs = append(ivs, home(0, 1440))
		default:
			if day.Equal(dayOff) {
				ivs = append(ivs, home(0, 1440))
				continue
			}
			leaveMin, returnMin := 480.0, 1050.0
			if day.Equal(lateDay) {
				leaveMin, returnMin = 525, 1170
			}
			ivs = append(ivs, home(0, leaveMin), away(leaveMin, returnMin), home(returnMin, 1440))
		}
	}
	if err := st.InsertPersonIntervals(p.ID, ivs); err != nil {
		t.Fatal(err)
	}
	return p.ID
}

func TestModelIgnoresDaysOffAndLateDays(t *testing.T) {
	st, loc := testStore(t)
	now := time.Now()
	id := seedWorkHistory(t, st, loc, now)
	e := New(st, loc, 20*time.Minute)

	m, err := e.Model(id)
	if err != nil {
		t.Fatal(err)
	}
	if m.Learning {
		t.Fatal("model should not be learning after 56 days")
	}

	var work *DayType
	for i := range m.Types {
		for _, b := range m.Types[i].Blocks {
			if b.StartMin > 460 && b.StartMin < 500 {
				work = &m.Types[i]
			}
		}
	}
	if work == nil {
		t.Fatalf("no morning work block found in %+v", m.Types)
	}
	if len(work.Blocks) != 1 {
		t.Fatalf("work block duplicated: %+v", work.Blocks)
	}
	block := work.Blocks[0]
	// The block edge is quantised to a 5-minute bin and shifted by smoothing,
	// but the departure estimate itself comes from the observed times.
	if med := weightedMedian(block.Departures); math.Abs(med-480) > 3 {
		t.Fatalf("departure median = %.1f, want about 480", med)
	}
	if math.Abs(block.EndMin-1050) > 20 {
		t.Fatalf("return median = %.0f, want about 1050", block.EndMin)
	}
	// 8 weeks of weekdays, minus the day off (the late day still departs).
	if block.SupportDays < 30 {
		t.Fatalf("support = %d, want at least 30", block.SupportDays)
	}
	// Saturday is its own type.
	var satFound bool
	for _, dt := range m.Types {
		if len(dt.Keys) == 1 && dt.Keys[0]%7 == int(time.Saturday) {
			satFound = true
		}
	}
	if !satFound {
		t.Fatalf("Saturday should be its own day type: %+v", m.Types)
	}
}

// seedMarkerHistory writes eight weeks of a weekday routine and leaves the
// person home all day on homeDay. The final interval is open, so the person is
// currently home.
func seedMarkerHistory(t *testing.T, st *store.Store, loc *time.Location, now, homeDay time.Time) int64 {
	t.Helper()
	p, err := st.CreatePerson("Marker", "marker", "#000")
	if err != nil {
		t.Fatal(err)
	}
	today := midnight(now.In(loc), loc)
	var ivs []store.Interval
	for d := today.AddDate(0, 0, -56); d.Before(today); d = d.AddDate(0, 0, 1) {
		day := d
		home := func(from, to float64) store.Interval {
			return store.Interval{Start: at(day, from), End: at(day, to), State: true}
		}
		away := func(from, to float64) store.Interval {
			return store.Interval{Start: at(day, from), End: at(day, to), State: false}
		}
		switch day.Weekday() {
		case time.Saturday:
			ivs = append(ivs, home(0, 600), away(600, 720), home(720, 1440))
		case time.Sunday:
			ivs = append(ivs, home(0, 1440))
		default:
			if day.Equal(homeDay) {
				ivs = append(ivs, home(0, 1440))
				continue
			}
			ivs = append(ivs, home(0, 480), away(480, 1050), home(1050, 1440))
		}
	}
	// An open interval makes the person home right now.
	ivs = append(ivs, store.Interval{Start: today, State: true})
	if err := st.InsertPersonIntervals(p.ID, ivs); err != nil {
		t.Fatal(err)
	}
	return p.ID
}

func TestOneOffMarkerDropsTheDayFromTraining(t *testing.T) {
	st, loc := testStore(t)
	now := time.Now()
	today := midnight(now.In(loc), loc)
	sick := today
	for sick.Weekday() != time.Wednesday {
		sick = sick.AddDate(0, 0, -1)
	}
	id := seedMarkerHistory(t, st, loc, now, sick)
	e := New(st, loc, 20*time.Minute)

	before, err := e.Model(id)
	if err != nil {
		t.Fatal(err)
	}
	key := keyFor(before.CycleAnchor, sick, before.CycleWeeks, loc)
	if before.Days[key].Samples < 2 {
		t.Fatalf("need several samples on the sick weekday, got %d", before.Days[key].Samples)
	}
	beforeSamples := before.Days[key].Samples
	beforeAway := before.Days[key].AwayFrac

	if _, err := st.AddDayMarker(id, store.DayMarkerOneOff, sick.Format("2006-01-02"), "sick day"); err != nil {
		t.Fatal(err)
	}
	e.Invalidate(id)
	after, err := e.Model(id)
	if err != nil {
		t.Fatal(err)
	}
	if after.TotalDays != before.TotalDays-1 {
		t.Fatalf("total days = %d, want %d", after.TotalDays, before.TotalDays-1)
	}
	if after.Days[key].Samples != beforeSamples-1 {
		t.Fatalf("sick weekday samples = %d, want %d", after.Days[key].Samples, beforeSamples-1)
	}
	if after.Days[key].AwayFrac <= beforeAway {
		t.Fatalf("removing a home day should raise away fraction: before %.3f after %.3f", beforeAway, after.Days[key].AwayFrac)
	}
	if label, ok := after.MarkerFor(sick, loc); !ok || label != DayMarkerLabel(store.DayMarkerOneOff) {
		t.Fatalf("sick day marker = %q, %v", label, ok)
	}
	if _, ok := after.MarkerFor(sick.AddDate(0, 0, 7), loc); ok {
		t.Fatal("one-off marker must not repeat next week")
	}
}

func TestScheduledMarkerDropsEveryCycleOccurrence(t *testing.T) {
	st, loc := testStore(t)
	now := time.Now()
	today := midnight(now.In(loc), loc)
	dayOff := today
	for dayOff.Weekday() != time.Wednesday {
		dayOff = dayOff.AddDate(0, 0, -1)
	}
	id := seedMarkerHistory(t, st, loc, now, dayOff)
	if err := st.UpdatePersonCycle(id, "manual", 2, mondayOf(today, loc)); err != nil {
		t.Fatal(err)
	}
	e := New(st, loc, 20*time.Minute)

	before, err := e.Model(id)
	if err != nil {
		t.Fatal(err)
	}
	if before.CycleWeeks != 2 {
		t.Fatalf("cycle = %d, want 2", before.CycleWeeks)
	}
	key := keyFor(before.CycleAnchor, dayOff, before.CycleWeeks, loc)
	otherKey := key + 7
	if otherKey >= before.Keys {
		otherKey -= 14
	}
	beforeSamples := before.Days[key].Samples
	otherSamples := before.Days[otherKey].Samples
	if beforeSamples == 0 || otherSamples == 0 {
		t.Fatalf("need samples on both parities: %d and %d", beforeSamples, otherSamples)
	}

	if _, err := st.AddDayMarker(id, store.DayMarkerScheduled, dayOff.Format("2006-01-02"), "every other Wednesday"); err != nil {
		t.Fatal(err)
	}
	e.Invalidate(id)
	after, err := e.Model(id)
	if err != nil {
		t.Fatal(err)
	}
	if after.TotalDays != before.TotalDays-beforeSamples {
		t.Fatalf("total days = %d, want %d", after.TotalDays, before.TotalDays-beforeSamples)
	}
	if after.Days[key].Samples != 0 {
		t.Fatalf("scheduled key still has %d samples", after.Days[key].Samples)
	}
	if after.Days[otherKey].Samples != otherSamples {
		t.Fatalf("other parity samples = %d, want %d", after.Days[otherKey].Samples, otherSamples)
	}
	if label, ok := after.MarkerFor(dayOff, loc); !ok || label != DayMarkerLabel(store.DayMarkerScheduled) {
		t.Fatalf("scheduled marker = %q, %v", label, ok)
	}
	if _, ok := after.MarkerFor(dayOff.AddDate(0, 0, 14), loc); !ok {
		t.Fatal("scheduled marker should repeat after one cycle")
	}
	if _, ok := after.MarkerFor(dayOff.AddDate(0, 0, 7), loc); ok {
		t.Fatal("scheduled marker must not apply to the other parity")
	}
}

func TestMarkedDaySuppressesForecast(t *testing.T) {
	st, loc := testStore(t)
	now := time.Now()
	today := midnight(now.In(loc), loc)
	id := seedMarkerHistory(t, st, loc, now, today.AddDate(0, 0, -20))
	if _, err := st.AddDayMarker(id, store.DayMarkerOneOff, today.Format("2006-01-02"), "sick"); err != nil {
		t.Fatal(err)
	}
	e := New(st, loc, 20*time.Minute)

	res, err := e.Predict(id, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.State != "home" {
		t.Fatalf("state = %q, want home", res.State)
	}
	if res.Marker != DayMarkerLabel(store.DayMarkerOneOff) {
		t.Fatalf("marker = %q", res.Marker)
	}
	if res.NextLeave != nil {
		t.Fatalf("marked home day should have no departure forecast: %+v", res.NextLeave)
	}
	if len(res.HomeProb) > 0 && res.HomeProb[0].P != 0.5 {
		t.Fatalf("marked day probability = %.2f, want 0.5", res.HomeProb[0].P)
	}

	m, err := e.Model(id)
	if err != nil {
		t.Fatal(err)
	}
	if est := e.returnEstimate(m, at(today, 480), at(today, 720)); est != nil {
		t.Fatalf("marked leave day should have no return forecast: %+v", est)
	}
}

func TestReturnEstimate(t *testing.T) {
	st, loc := testStore(t)
	now := time.Now()
	id := seedWorkHistory(t, st, loc, now)
	e := New(st, loc, 20*time.Minute)
	m, err := e.Model(id)
	if err != nil {
		t.Fatal(err)
	}

	// Pick the most recent past Monday and pretend the person left at 08:00.
	today := midnight(now.In(loc), loc)
	day := today
	for day.Weekday() != time.Monday {
		day = day.AddDate(0, 0, -1)
	}
	leave := at(day, 480)
	noon := at(day, 720)

	est := e.returnEstimate(m, leave, noon)
	if est == nil {
		t.Fatal("no estimate")
	}
	if got := est.At.Sub(day).Minutes(); math.Abs(got-1050) > 20 {
		t.Fatalf("predicted return %.0f minutes, want about 1050", got)
	}
	if est.At.Before(est.Low) || est.At.After(est.High) {
		t.Fatalf("point outside range: %+v", est)
	}
	if est.Support < 6 {
		t.Fatalf("support = %d, want at least 6", est.Support)
	}
	if est.Confidence == "low" {
		t.Fatalf("expected a confident estimate, got %+v", est)
	}

	// At 22:00 the person is overdue, so the estimate must be in the future.
	lateNow := at(day, 22*60)
	late := e.returnEstimate(m, leave, lateNow)
	if late == nil {
		t.Fatal("no late estimate")
	}
	if late.At.Before(lateNow) {
		t.Fatalf("late estimate %v is before now %v", late.At, lateNow)
	}
	if late.Basis == est.Basis {
		t.Fatalf("late estimate should change basis, got %q", late.Basis)
	}
}

func TestFridayReturnUsesFridayHistory(t *testing.T) {
	st, loc := testStore(t)
	now := time.Now()
	p, err := st.CreatePerson("Fri", "fri", "#000")
	if err != nil {
		t.Fatal(err)
	}
	today := midnight(now.In(loc), loc)
	var ivs []store.Interval
	for d := today.AddDate(0, 0, -56); d.Before(today); d = d.AddDate(0, 0, 1) {
		day := d
		home := func(from, to float64) store.Interval {
			return store.Interval{Start: at(day, from), End: at(day, to), State: true}
		}
		away := func(from, to float64) store.Interval {
			return store.Interval{Start: at(day, from), End: at(day, to), State: false}
		}
		switch day.Weekday() {
		case time.Saturday, time.Sunday:
			ivs = append(ivs, home(0, 1440))
		case time.Friday:
			ivs = append(ivs, home(0, 480), away(480, 960), home(960, 1440))
		default:
			ivs = append(ivs, home(0, 480), away(480, 1050), home(1050, 1440))
		}
	}
	if err := st.InsertPersonIntervals(p.ID, ivs); err != nil {
		t.Fatal(err)
	}
	e := New(st, loc, 20*time.Minute)
	m, err := e.Model(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Find the most recent Friday and predict from a Friday departure.
	day := today
	for day.Weekday() != time.Friday {
		day = day.AddDate(0, 0, -1)
	}
	est := e.returnEstimate(m, at(day, 480), at(day, 720))
	if est == nil {
		t.Fatal("no estimate")
	}
	if got := est.At.Sub(day).Minutes(); math.Abs(got-960) > 20 {
		t.Fatalf("Friday return %.0f, want about 960", got)
	}
}

func TestMinutesLabel(t *testing.T) {
	cases := map[float64]string{0: "00:00", 480: "08:00", 1050: "17:30", 1470: "00:30", -30: "23:30"}
	for in, want := range cases {
		if got := MinutesLabel(in); got != want {
			t.Fatalf("MinutesLabel(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestNoHistoryDoesNotInventARoutine(t *testing.T) {
	st, loc := testStore(t)
	now := time.Now()
	p, err := st.CreatePerson("New", "new", "#000")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InsertPersonIntervals(p.ID, []store.Interval{
		{Start: now.Add(-30 * time.Minute), State: false},
	}); err != nil {
		t.Fatal(err)
	}
	e := New(st, loc, 20*time.Minute)
	m, err := e.Model(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m.TotalDays != 0 || len(m.Types) != 0 {
		t.Fatalf("new person should have no model yet: days=%d types=%d", m.TotalDays, len(m.Types))
	}
	res, err := e.Predict(p.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.State != "away" {
		t.Fatalf("state = %q, want away", res.State)
	}
	if res.Return != nil || res.NextLeave != nil {
		t.Fatalf("unexpected estimate for a new person: %+v", res)
	}
	if len(res.HomeProb) != 0 {
		t.Fatalf("home probability should be empty, got %d points", len(res.HomeProb))
	}
}

func TestTodayCurveShowsRecordedPresence(t *testing.T) {
	st, loc := testStore(t)
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, loc)
	id := seedWorkHistory(t, st, loc, now)
	today := midnight(now, loc)
	if err := st.InsertPersonIntervals(id, []store.Interval{
		{Start: today, End: at(today, 600), State: true},
		{Start: at(today, 600), End: at(today, 720), State: false},
		{Start: at(today, 720), End: now, State: true},
	}); err != nil {
		t.Fatal(err)
	}
	e := New(st, loc, 20*time.Minute)
	m, err := e.build(id, now)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Today.Active {
		t.Fatal("today should be active")
	}
	if want := KeyForDate(m, today, loc); m.Today.Key != want {
		t.Fatalf("today key = %d, want %d", m.Today.Key, want)
	}
	if m.Today.Start != 0 || m.Today.Until != 900 {
		t.Fatalf("today window = %.0f-%.0f, want 0-900", m.Today.Start, m.Today.Until)
	}
	bin := func(minutes float64) int { return int(minutes) / BinMinutes }
	if got := m.Today.Curve[bin(540)]; got < 0.99 {
		t.Fatalf("09:00 should be home, got %.2f", got)
	}
	if got := m.Today.Curve[bin(630)]; got > 0.01 {
		t.Fatalf("10:30 should be away, got %.2f", got)
	}
	if got := m.Today.Curve[bin(800)]; got < 0.99 {
		t.Fatalf("13:20 should be home, got %.2f", got)
	}
}

func TestTodayCurveWithoutCompleteDays(t *testing.T) {
	st, loc := testStore(t)
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, loc)
	p, err := st.CreatePerson("New", "new", "#000")
	if err != nil {
		t.Fatal(err)
	}
	today := midnight(now, loc)
	if err := st.InsertPersonIntervals(p.ID, []store.Interval{
		{Start: at(today, 540), State: true},
	}); err != nil {
		t.Fatal(err)
	}
	e := New(st, loc, 20*time.Minute)
	m, err := e.build(p.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if m.TotalDays != 0 {
		t.Fatalf("total days = %d, want 0", m.TotalDays)
	}
	if !m.Today.Active {
		t.Fatal("today should be active without complete days")
	}
	if m.Today.Start != 540 || m.Today.Until != 900 {
		t.Fatalf("today window = %.0f-%.0f, want 540-900", m.Today.Start, m.Today.Until)
	}
	bin := func(minutes float64) int { return int(minutes) / BinMinutes }
	if got := m.Today.Curve[bin(720)]; got < 0.99 {
		t.Fatalf("12:00 should be home, got %.2f", got)
	}
}
