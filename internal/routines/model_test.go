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
		if len(dt.Weekdays) == 1 && dt.Weekdays[0] == int(time.Saturday) {
			satFound = true
		}
	}
	if !satFound {
		t.Fatalf("Saturday should be its own day type: %+v", m.Types)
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
