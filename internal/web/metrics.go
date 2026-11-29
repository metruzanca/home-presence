package web

import (
	"fmt"
	"net/http"
	"time"
)

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	people, _ := s.st.People()
	devices, _ := s.st.Devices()
	col := s.col.Status()
	poll, _ := s.st.LastPoll()

	var online, assigned int
	for _, d := range devices {
		if d.Online {
			online++
		}
		if d.PersonID != nil && !d.Ignored && d.Kind != "infra" {
			assigned++
		}
	}

	var home, away, unknown int
	for _, p := range people {
		res, err := s.engine.Predict(p.ID, time.Now())
		if err != nil || res == nil {
			unknown++
			continue
		}
		switch res.State {
		case "home":
			home++
		case "away":
			away++
		default:
			unknown++
		}
	}

	var resolved, errSum int
	for _, p := range people {
		preds, _ := s.st.RecentPredictions(p.ID, 50)
		for _, pr := range preds {
			if pr.ResolvedAt != nil && pr.ErrorS != nil {
				resolved++
				if *pr.ErrorS < 0 {
					errSum += int(-*pr.ErrorS)
				} else {
					errSum += int(*pr.ErrorS)
				}
			}
		}
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	fmt.Fprintf(w, "# HELP home_presence_poll_ok Whether the last router poll succeeded.\n")
	fmt.Fprintf(w, "# TYPE home_presence_poll_ok gauge\n")
	ok := 0
	if col.Failures == 0 && !col.LastOK.IsZero() {
		ok = 1
	}
	fmt.Fprintf(w, "home_presence_poll_ok %d\n", ok)
	fmt.Fprintf(w, "# TYPE home_presence_poll_age_seconds gauge\n")
	age := 0.0
	if !col.LastOK.IsZero() {
		age = time.Since(col.LastOK).Seconds()
	}
	fmt.Fprintf(w, "home_presence_poll_age_seconds %.0f\n", age)
	fmt.Fprintf(w, "# TYPE home_presence_devices_total gauge\n")
	fmt.Fprintf(w, "home_presence_devices_total %d\n", len(devices))
	fmt.Fprintf(w, "# TYPE home_presence_devices_online gauge\n")
	fmt.Fprintf(w, "home_presence_devices_online %d\n", online)
	fmt.Fprintf(w, "# TYPE home_presence_presence_devices gauge\n")
	fmt.Fprintf(w, "home_presence_presence_devices %d\n", assigned)
	fmt.Fprintf(w, "# TYPE home_presence_people_home gauge\n")
	fmt.Fprintf(w, "home_presence_people_home %d\n", home)
	fmt.Fprintf(w, "# TYPE home_presence_people_away gauge\n")
	fmt.Fprintf(w, "home_presence_people_away %d\n", away)
	fmt.Fprintf(w, "# TYPE home_presence_predictions_resolved_total counter\n")
	fmt.Fprintf(w, "home_presence_predictions_resolved_total %d\n", resolved)
	fmt.Fprintf(w, "# TYPE home_presence_prediction_mae_seconds gauge\n")
	mae := 0.0
	if resolved > 0 {
		mae = float64(errSum) / float64(resolved)
	}
	fmt.Fprintf(w, "home_presence_prediction_mae_seconds %.0f\n", mae)
	fmt.Fprintf(w, "# TYPE home_presence_last_poll_devices gauge\n")
	fmt.Fprintf(w, "home_presence_last_poll_devices %d\n", poll.Devices)
	fmt.Fprintf(w, "# TYPE home_presence_last_poll_stations gauge\n")
	fmt.Fprintf(w, "home_presence_last_poll_stations %d\n", poll.Stations)
}
