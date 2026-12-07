package web

import (
	"fmt"
	"html/template"
	"strings"
	"time"

	"home-presence/internal/routines"
)

// heatmap renders the cycle presence heatmap as inline SVG. For a two-week
// cycle it has fourteen rows: Week A Monday through Week B Sunday. The row for
// the current day overlays today's recorded presence on the learned pattern so
// the day fills in through the day instead of waiting until it is complete.
func (s *Server) heatmap(m *routines.PersonModel, color string, now time.Time) template.HTML {
	cycle := m.CycleWeeks
	if cycle < 1 {
		cycle = 1
	}
	order := []int{1, 2, 3, 4, 5, 6, 0}
	var keys []int
	for p := 0; p < cycle; p++ {
		for _, wd := range order {
			keys = append(keys, p*7+wd)
		}
	}

	const (
		left  = 52
		top   = 18
		cellW = 13
		cellH = 16
		cols  = 48 // 30 minute cells
	)
	width := left + cols*cellW + 8
	height := top + len(keys)*cellH + 6
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="heatmap" viewBox="0 0 %d %d" role="img" aria-label="Presence heatmap">`, width, height)

	// Hour labels.
	for h := 0; h <= 24; h += 3 {
		x := left + h*2*cellW - 5
		if h == 24 {
			x = left + 24*2*cellW - 12
		}
		fmt.Fprintf(&b, `<text class="hm-axis" x="%d" y="%d">%02d</text>`, x, 11, h)
	}

	for row, key := range keys {
		y := top + row*cellH
		label := routines.KeyDisplay(key, cycle)
		fmt.Fprintf(&b, `<text class="hm-day" x="0" y="%d">%s</text>`, y+11, label)
		curve := s.keyCurve(m, key)
		samples := 0
		if key >= 0 && key < len(m.Days) {
			samples = m.Days[key].Samples
		}
		recorded := m.Today.Active && key == m.Today.Key
		for col := 0; col < cols; col++ {
			var p float64
			recordedBins := 0
			for k := 0; k < 6; k++ {
				bin := col*6 + k
				if recorded && float64((bin+1)*routines.BinMinutes) <= m.Today.Until &&
					float64(bin*routines.BinMinutes) >= m.Today.Start {
					p += m.Today.Curve[bin]
					recordedBins++
				} else {
					p += curve[bin]
				}
			}
			p /= 6
			x := left + col*cellW
			cls := "hm-cell"
			if samples == 0 && recordedBins == 0 {
				cls += " hm-nodata"
			}
			title := fmt.Sprintf("%s %02d:%02d, %s home", label, col/2, (col%2)*30, pct(p))
			if recordedBins > 0 {
				title = fmt.Sprintf("%s %02d:%02d, today %s", label, col/2, (col%2)*30, pct(p))
			}
			fmt.Fprintf(&b, `<rect class="%s" x="%d" y="%d" width="%d" height="%d" rx="2" fill="%s" fill-opacity="%.2f"><title>%s</title></rect>`,
				cls, x, y, cellW-1, cellH-2, color, 0.06+0.9*p, title)
		}
	}

	// Now marker on today's cycle row.
	nowKey := routines.KeyForDate(m, now, s.loc)
	for row, key := range keys {
		if key != nowKey {
			continue
		}
		minutes := now.In(s.loc).Hour()*60 + now.In(s.loc).Minute()
		x := left + float64(minutes)/30*cellW
		y := top + row*cellH
		fmt.Fprintf(&b, `<line class="hm-now" x1="%.0f" y1="%d" x2="%.0f" y2="%d"></line>`, x, y-2, x, y+cellH-2)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

func (s *Server) keyCurve(m *routines.PersonModel, key int) [routines.Bins]float64 {
	if key >= 0 && key < len(m.Days) && m.Days[key].Samples > 0 {
		return m.Days[key].Curve
	}
	if key >= 0 && key < len(m.KeyType) {
		if idx := m.KeyType[key]; idx >= 0 && idx < len(m.Types) {
			return m.Types[idx].Curve
		}
	}
	var flat [routines.Bins]float64
	for i := range flat {
		flat[i] = 0.5
	}
	return flat
}

// probStrip renders the next 12 hours of home probability.
func (s *Server) probStrip(color string, pts []probView) template.HTML {
	if len(pts) == 0 {
		return ""
	}
	const (
		barW   = 9
		barGap = 1
		height = 34
		top    = 4
	)
	width := len(pts)*(barW+barGap) + 2
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="strip" viewBox="0 0 %d %d" role="img" aria-label="Home probability, next 12 hours">`, width, height)
	for i, p := range pts {
		x := 1 + i*(barW+barGap)
		h := 22.0
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" rx="1" fill="%s" fill-opacity="%.2f"><title>%s, %s home</title></rect>`,
			x, top, barW, int(h), color, 0.08+0.9*p.P, p.Label, pct(p.P))
	}
	// Tick labels roughly every three hours.
	for _, i := range []int{0, 12, 24, 36, len(pts) - 1} {
		if i < 0 || i >= len(pts) {
			continue
		}
		x := 1 + i*(barW+barGap)
		fmt.Fprintf(&b, `<text class="strip-axis" x="%d" y="%d">%s</text>`, x, height-2, pts[i].Label)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

func weekdayShort(wd int) string {
	return [...]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}[wd]
}

func pct(p float64) string {
	return fmt.Sprintf("%.0f%%", p*100)
}
