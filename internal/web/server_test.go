package web

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"home-presence/internal/collector"
	"home-presence/internal/config"
	"home-presence/internal/routines"
	"home-presence/internal/store"
)

func TestTemplatesParse(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := &config.Config{Location: time.UTC}
	if _, err := New(st, nil, nil, cfg, slog.Default()); err != nil {
		t.Fatal(err)
	}
}

func TestPersonPageMarkers(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	loc := time.UTC
	cfg := &config.Config{Location: loc}
	engine := routines.New(st, loc, 20*time.Minute)
	col := collector.New(nil, st, time.Minute, 5*time.Minute, slog.Default())
	srv, err := New(st, engine, col, cfg, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	person, err := st.CreatePerson("Sam", "sam", "#fff")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDayMarker(person.ID, store.DayMarkerScheduled, "2026-12-04", "every other Friday"); err != nil {
		t.Fatal(err)
	}

	handler := srv.Handler()
	path := "/person/" + strconv.FormatInt(person.ID, 10)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"Days off", "Scheduled day off", "every other Friday"} {
		if !strings.Contains(body, want) {
			t.Fatalf("page is missing %q", want)
		}
	}

	form := url.Values{
		"kind": {store.DayMarkerOneOff},
		"day":  {"2026-12-05"},
		"note": {"sick day"},
	}
	req := httptest.NewRequest(http.MethodPost, "/people/"+strconv.FormatInt(person.ID, 10)+"/markers",
		strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST marker = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); got != path {
		t.Fatalf("redirect = %q, want %q", got, path)
	}
	markers, err := st.DayMarkers(person.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(markers) != 2 {
		t.Fatalf("markers = %d, want 2", len(markers))
	}
}

func TestHeatmapShowsTodaySoFar(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := &config.Config{Location: time.UTC}
	srv, err := New(st, nil, nil, cfg, slog.Default())
	if err != nil {
		t.Fatal(err)
	}

	m := &routines.PersonModel{CycleWeeks: 1, Keys: 7, Days: make([]routines.DayModel, 7), KeyType: make([]int, 7)}
	for i := range m.KeyType {
		m.KeyType[i] = -1
	}
	m.Today = routines.Today{Key: 1, Until: 12 * 60, Active: true}
	for i := range m.Today.Curve {
		m.Today.Curve[i] = 1
	}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) // Monday noon
	out := string(srv.heatmap(m, "#fff", now))

	if strings.Contains(out, `class="hm-cell hm-nodata" x="52" y="18"`) {
		t.Fatal("today's elapsed first cell should not be marked as no data")
	}
	if !strings.Contains(out, "Mon 00:00, today 100%") {
		t.Fatal("today's recorded cells should be labelled as today")
	}
	if !strings.Contains(out, `class="hm-cell hm-nodata" x="364" y="18"`) {
		t.Fatal("today's future cells should still be marked as no data")
	}
	if !strings.Contains(out, "Mon 12:30, 50% home") {
		t.Fatal("today's future cells should use the learned curve")
	}
}
