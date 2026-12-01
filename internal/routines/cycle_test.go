package routines

import (
	"fmt"
	"testing"
	"time"

	"home-presence/internal/store"
)

// seedRotation writes a long history with a rotation of the given length. On
// the weekend of parity workParity the person works; other weekends are free.
// Weekdays always follow a 08:00-17:30 routine.
func seedRotation(t *testing.T, st *store.Store, loc *time.Location, now time.Time, cycle, workParity int, jitter bool) int64 {
	t.Helper()
	p, err := st.CreatePerson("Rotation", fmt.Sprintf("rot-%d-%d-%v", cycle, workParity, jitter), "#000")
	if err != nil {
		t.Fatal(err)
	}
	today := midnight(now.In(loc), loc)
	start := today.AddDate(0, 0, -140)
	var ivs []store.Interval
	for d := start; d.Before(today); d = d.AddDate(0, 0, 1) {
		day := d
		home := func(from, to float64) store.Interval {
			return store.Interval{Start: at(day, from), End: at(day, to), State: true}
		}
		away := func(from, to float64) store.Interval {
			return store.Interval{Start: at(day, from), End: at(day, to), State: false}
		}
		weekIdx := int(midnight(day, loc).Sub(midnight(start, loc)).Hours()/24) / 7
		parity := weekIdx % cycle
		leave, ret := 480.0, 1050.0
		if jitter {
			leave += float64((weekIdx*37+int(day.Weekday())*13)%30) - 15
			ret += float64((weekIdx*53+int(day.Weekday())*17)%40) - 20
		}
		switch day.Weekday() {
		case time.Saturday, time.Sunday:
			if parity == workParity {
				ivs = append(ivs, home(0, 540), away(540, 900), home(900, 1440))
			} else {
				ivs = append(ivs, home(0, 1440))
			}
		default:
			ivs = append(ivs, home(0, leave), away(leave, ret), home(ret, 1440))
		}
	}
	if err := st.InsertPersonIntervals(p.ID, ivs); err != nil {
		t.Fatal(err)
	}
	return p.ID
}

func TestDetectsTwoWeekCycle(t *testing.T) {
	st, loc := testStore(t)
	now := time.Now()
	id := seedRotation(t, st, loc, now, 2, 0, true)
	e := New(st, loc, 20*time.Minute)
	m, err := e.Model(id)
	if err != nil {
		t.Fatal(err)
	}
	if m.DetectedWeeks != 2 {
		t.Fatalf("detected %d-week cycle, want 2 (%s)", m.DetectedWeeks, m.DetectedConfidence)
	}
	if m.CycleWeeks != 2 {
		t.Fatalf("effective cycle = %d, want 2", m.CycleWeeks)
	}
	if m.DetectedConfidence != "high" && m.DetectedConfidence != "medium" {
		t.Fatalf("confidence = %q, want medium or high", m.DetectedConfidence)
	}
	if m.Keys != 14 || len(m.Days) != 14 {
		t.Fatalf("keys = %d days = %d, want 14", m.Keys, len(m.Days))
	}
	// The working weekend should be separate from the free weekend.
	var working, free int
	for k := 0; k < m.Keys; k++ {
		if k%7 != int(time.Saturday) && k%7 != int(time.Sunday) {
			continue
		}
		if m.Days[k].AwayFrac > 0.3 {
			working++
		} else if m.Days[k].Samples > 0 {
			free++
		}
	}
	if working != 2 || free != 2 {
		t.Fatalf("weekend split: %d working, %d free, want 2 and 2", working, free)
	}
}

func TestWeeklyHistoryIsNotACycle(t *testing.T) {
	st, loc := testStore(t)
	now := time.Now()
	id := seedWorkHistory(t, st, loc, now)
	e := New(st, loc, 20*time.Minute)
	m, err := e.Model(id)
	if err != nil {
		t.Fatal(err)
	}
	if m.CycleWeeks != 1 || m.DetectedWeeks != 1 {
		t.Fatalf("weekly history detected as %d-week cycle (effective %d)", m.DetectedWeeks, m.CycleWeeks)
	}
	if m.Keys != 7 {
		t.Fatalf("keys = %d, want 7", m.Keys)
	}
}

func TestCycleDetectionIgnoresPhase(t *testing.T) {
	st, loc := testStore(t)
	now := time.Now()
	first := seedRotation(t, st, loc, now, 2, 0, true)
	second := seedRotation(t, st, loc, now, 2, 1, true)
	e := New(st, loc, 20*time.Minute)
	for _, id := range []int64{first, second} {
		m, err := e.Model(id)
		if err != nil {
			t.Fatal(err)
		}
		if m.CycleWeeks != 2 {
			t.Fatalf("person %d: cycle = %d, want 2", id, m.CycleWeeks)
		}
	}
}

func TestManualCycleBeforeHistory(t *testing.T) {
	st, loc := testStore(t)
	now := time.Now()
	p, err := st.CreatePerson("New", "new-cycle", "#000")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdatePersonCycle(p.ID, "manual", 2, midnight(now.In(loc), loc)); err != nil {
		t.Fatal(err)
	}
	e := New(st, loc, 20*time.Minute)
	m, err := e.Model(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m.CycleWeeks != 2 || m.Keys != 14 || m.CycleMode != "manual" {
		t.Fatalf("empty manual model: weeks=%d keys=%d mode=%q", m.CycleWeeks, m.Keys, m.CycleMode)
	}
}

func TestManualCycleOverride(t *testing.T) {
	st, loc := testStore(t)
	now := time.Now()
	id := seedWorkHistory(t, st, loc, now)
	e := New(st, loc, 20*time.Minute)
	anchor := midnight(now.In(loc), loc)

	if err := st.UpdatePersonCycle(id, "manual", 2, anchor); err != nil {
		t.Fatal(err)
	}
	e.Invalidate(id)
	m, err := e.Model(id)
	if err != nil {
		t.Fatal(err)
	}
	if m.CycleWeeks != 2 || m.CycleMode != "manual" || m.Keys != 14 {
		t.Fatalf("manual override: weeks=%d mode=%q keys=%d", m.CycleWeeks, m.CycleMode, m.Keys)
	}

	if err := st.UpdatePersonCycle(id, "off", 2, anchor); err != nil {
		t.Fatal(err)
	}
	e.Invalidate(id)
	m, err = e.Model(id)
	if err != nil {
		t.Fatal(err)
	}
	if m.CycleWeeks != 1 || m.CycleMode != "off" || m.Keys != 7 {
		t.Fatalf("cycle off: weeks=%d mode=%q keys=%d", m.CycleWeeks, m.CycleMode, m.Keys)
	}
}
