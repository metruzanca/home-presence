// Package presence turns stored intervals into away episodes and reports
// whether a person is home right now.
package presence

import (
	"sort"
	"time"

	"home-presence/internal/store"
)

// Episode is one contiguous absence from home.
type Episode struct {
	Leave  time.Time
	Return time.Time // zero while still away
}

// Open reports whether the episode has not ended yet.
func (e Episode) Open() bool { return e.Return.IsZero() }

// Duration returns the length of a completed episode.
func (e Episode) Duration() time.Duration {
	if e.Open() {
		return 0
	}
	return e.Return.Sub(e.Leave)
}

// Episodes derives away episodes from person intervals. Intervals must be
// sorted by start. Open episodes are returned with a zero Return.
func Episodes(intervals []store.Interval) []Episode {
	sort.Slice(intervals, func(i, j int) bool { return intervals[i].Start.Before(intervals[j].Start) })
	var out []Episode
	var cur *Episode
	for _, iv := range intervals {
		switch {
		case !iv.State && cur == nil:
			cur = &Episode{Leave: iv.Start}
		case iv.State && cur != nil:
			cur.Return = iv.Start
			out = append(out, *cur)
			cur = nil
		}
	}
	if cur != nil {
		out = append(out, *cur)
	}
	return out
}

// Current returns the state and the start of the current span.
func Current(intervals []store.Interval, now time.Time) (home bool, since time.Time, known bool) {
	var best *store.Interval
	for i := range intervals {
		iv := intervals[i]
		if iv.Start.After(now) {
			continue
		}
		if !iv.End.IsZero() && iv.End.Before(now) {
			continue
		}
		best = &intervals[i]
	}
	if best == nil {
		return false, time.Time{}, false
	}
	return best.State, best.Start, true
}
