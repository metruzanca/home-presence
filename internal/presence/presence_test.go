package presence

import (
	"testing"
	"time"

	"home-presence/internal/store"
)

func TestEpisodes(t *testing.T) {
	base := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	ivs := []store.Interval{
		{Start: base, End: base.Add(8 * time.Hour), State: true},
		{Start: base.Add(8 * time.Hour), End: base.Add(17 * time.Hour), State: false},
		{Start: base.Add(17 * time.Hour), End: base.Add(19 * time.Hour), State: true},
		{Start: base.Add(19 * time.Hour), State: false},
	}
	eps := Episodes(ivs)
	if len(eps) != 2 {
		t.Fatalf("episodes = %d, want 2", len(eps))
	}
	if d := eps[0].Duration(); d != 9*time.Hour {
		t.Fatalf("first duration = %v", d)
	}
	if !eps[1].Open() {
		t.Fatal("second episode should be open")
	}

	home, since, known := Current(ivs, base.Add(18*time.Hour))
	if !known || !home || !since.Equal(base.Add(17*time.Hour)) {
		t.Fatalf("current = %v %v %v", home, since, known)
	}
	home, _, _ = Current(ivs, base.Add(20*time.Hour))
	if home {
		t.Fatal("should be away at 20:00")
	}
}
