package notify

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"home-presence/internal/routines"
	"home-presence/internal/store"
)

func testStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func at(day time.Time, minutes float64) time.Time {
	return day.Add(time.Duration(minutes * float64(time.Minute)))
}

func TestRecorderRecordsEveryPersonTransition(t *testing.T) {
	st := testStore(t)
	loc := time.UTC
	now := time.Now().In(loc).Truncate(time.Second)

	sam, err := st.CreatePerson("Sam", "sam", "#fff")
	if err != nil {
		t.Fatal(err)
	}
	jen, err := st.CreatePerson("Jen", "jen", "#fff")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InsertPersonIntervals(sam.ID, []store.Interval{{Start: now.Add(-2 * time.Hour), State: false}}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertPersonIntervals(jen.ID, []store.Interval{{Start: now.Add(-time.Hour), State: false}}); err != nil {
		t.Fatal(err)
	}

	engine := routines.New(st, loc, 20*time.Minute)
	rec := NewRecorder(st, engine, loc, Options{LateWindow: 15 * time.Minute, ReturnSoonLead: 15 * time.Minute, EarlyLate: true, NewDevices: true}, testLogger())

	rec.OnPersonChange(sam.ID, false, now)
	rec.OnPersonChange(jen.ID, false, now)
	list, err := st.Events(store.EventQuery{Limit: 10})
	if err != nil || len(list) != 2 {
		t.Fatalf("events = %+v err=%v", list, err)
	}
	if list[0].Kind != "left" || list[1].Kind != "left" {
		t.Fatalf("expected two left events: %+v", list)
	}
	if list[0].PersonName != "Jen" || list[1].PersonName != "Sam" {
		t.Fatalf("missing person names: %+v", list)
	}

	if err := st.InsertPersonIntervals(sam.ID, []store.Interval{{Start: now, State: true}}); err != nil {
		t.Fatal(err)
	}
	rec.OnPersonChange(sam.ID, true, now)
	list, _ = st.Events(store.EventQuery{Limit: 10})
	if len(list) != 3 || list[0].Kind != "arrived" {
		t.Fatalf("expected an arrival event: %+v", list)
	}
}

func TestRecorderNewDevice(t *testing.T) {
	st := testStore(t)
	loc := time.UTC
	now := time.Now().In(loc).Truncate(time.Second)
	if err := st.UpsertDevice(store.DeviceMeta{MAC: "aa:bb:cc:dd:ee:ff", Name: "New Phone", Vendor: "Apple"}, now); err != nil {
		t.Fatal(err)
	}
	engine := routines.New(st, loc, 20*time.Minute)
	rec := NewRecorder(st, engine, loc, Options{LateWindow: 15 * time.Minute, ReturnSoonLead: 15 * time.Minute, EarlyLate: true, NewDevices: true}, testLogger())
	rec.OnNewDevice("aa:bb:cc:dd:ee:ff")
	list, err := st.Events(store.EventQuery{Limit: 10})
	if err != nil || len(list) != 1 || list[0].Kind != "new_device" {
		t.Fatalf("new device event = %+v err=%v", list, err)
	}
	if list[0].DeviceMAC != "aa:bb:cc:dd:ee:ff" || list[0].Title != "New device: New Phone" {
		t.Fatalf("unexpected event: %+v", list[0])
	}
}

func seedRoutine(t *testing.T, st *store.Store, loc *time.Location, now time.Time) int64 {
	t.Helper()
	p, err := st.CreatePerson("Jen", "jen-routine", "#fff")
	if err != nil {
		t.Fatal(err)
	}
	today := time.Date(now.In(loc).Year(), now.In(loc).Month(), now.In(loc).Day(), 0, 0, 0, 0, loc)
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
		default:
			ivs = append(ivs, home(0, 480), away(480, 1050), home(1050, 1440))
		}
	}
	if err := st.InsertPersonIntervals(p.ID, ivs); err != nil {
		t.Fatal(err)
	}
	return p.ID
}

func TestCheckPredictionsReturnSoonAndLate(t *testing.T) {
	st := testStore(t)
	loc := time.UTC
	now := time.Now().In(loc).Truncate(time.Second)
	id := seedRoutine(t, st, loc, now)

	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	for day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
		day = day.AddDate(0, 0, 1)
	}
	// Leave on a weekday and keep the interval open.
	if err := st.InsertPersonIntervals(id, []store.Interval{{Start: at(day, 480), State: false}}); err != nil {
		t.Fatal(err)
	}
	engine := routines.New(st, loc, 20*time.Minute)
	rec := NewRecorder(st, engine, loc, Options{
		LateWindow: 15 * time.Minute, ReturnSoonLead: 15 * time.Minute,
		EarlyLate: true, NewDevices: true,
	}, testLogger())

	noon := at(day, 12*60)
	res, err := engine.Predict(id, noon)
	if err != nil || res.Return == nil {
		t.Fatalf("prediction: %+v err=%v", res, err)
	}
	if res.Return.ExpectedHigh.IsZero() {
		t.Fatal("expected window was not recorded")
	}

	rec.CheckPredictions(res.Return.At.Add(-5 * time.Minute))
	list, err := st.Events(store.EventQuery{Limit: 10})
	if err != nil || len(list) != 1 || list[0].Kind != "return_soon" {
		t.Fatalf("return soon event = %+v err=%v", list, err)
	}

	late := res.Return.ExpectedHigh.Add(30 * time.Minute)
	rec.CheckPredictions(late)
	list, _ = st.Events(store.EventQuery{Limit: 10})
	if len(list) != 2 {
		t.Fatalf("expected return soon and late: %+v", list)
	}
	if list[0].Kind != "late" {
		t.Fatalf("newest event should be late: %+v", list)
	}
}
