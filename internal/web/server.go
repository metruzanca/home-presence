// Package web serves the dashboard and JSON API.
package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"home-presence/internal/collector"
	"home-presence/internal/config"
	"home-presence/internal/routines"
	"home-presence/internal/store"
)

//go:embed templates/*.html static/*
var assets embed.FS

// Server holds the HTTP dependencies.
type Server struct {
	st           *store.Store
	engine       *routines.Engine
	col          *collector.Collector
	cfg          *config.Config
	loc          *time.Location
	log          *slog.Logger
	tmpl         map[string]*template.Template
	assetVersion string
}

// New builds a Server.
func New(st *store.Store, engine *routines.Engine, col *collector.Collector, cfg *config.Config, log *slog.Logger) (*Server, error) {
	s := &Server{
		st: st, engine: engine, col: col, cfg: cfg, loc: cfg.Location,
		log: log, tmpl: map[string]*template.Template{},
	}
	js, _ := assets.ReadFile("static/app.js")
	css, _ := assets.ReadFile("static/app.css")
	favicon, _ := assets.ReadFile("static/favicon.svg")
	sum := sha256.Sum256(append(append(js, css...), favicon...))
	s.assetVersion = hex.EncodeToString(sum[:])[:8]
	pages := []string{"index.html", "person.html", "devices.html", "settings.html", "notifications.html"}
	for _, page := range pages {
		funcs := template.FuncMap{
			"clock":     s.clock,
			"date":      s.date,
			"weekday":   s.weekday,
			"dur":       durText,
			"rel":       s.rel,
			"pct":       func(p float64) string { return fmt.Sprintf("%.0f%%", p*100) },
			"minutes":   routines.MinutesLabel,
			"join":      strings.Join,
			"lower":     strings.ToLower,
			"initial":   initial,
			"add":       func(a, b int) int { return a + b },
			"humanKind": humanKind,
			"short":     shortText,
			"anchorinput": func(t, now time.Time) string {
				if t.IsZero() {
					t = now
				}
				local := t.In(s.loc)
				offset := (int(local.Weekday()) + 6) % 7
				return local.AddDate(0, 0, -offset).Format("2006-01-02")
			},
		}
		t, err := template.New("layout").Funcs(funcs).ParseFS(assets, "templates/layout.html", "templates/"+page)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", page, err)
		}
		if err := addIcons(t); err != nil {
			return nil, fmt.Errorf("parse %s icons: %w", page, err)
		}
		s.tmpl[page] = t
	}
	return s, nil
}

// Handler returns the root handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	static, _ := fs.Sub(assets, "static")
	staticServer := http.StripPrefix("/static/", http.FileServer(http.FS(static)))
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Browsers otherwise keep an old app.js after a deploy.
		w.Header().Set("Cache-Control", "no-cache")
		staticServer.ServeHTTP(w, r)
	}))

	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /person/{id}", s.handlePerson)
	mux.HandleFunc("GET /devices", s.handleDevices)
	mux.HandleFunc("GET /settings", s.handleSettings)
	mux.HandleFunc("GET /notifications", s.handleNotifications)
	mux.HandleFunc("POST /notifications/read-all", s.handleNotificationsReadAll)
	mux.HandleFunc("POST /notifications/{id}/read", s.handleNotificationRead)

	mux.HandleFunc("POST /devices/{mac}", s.withToken(s.handleAssignDevice))
	mux.HandleFunc("POST /people", s.withToken(s.handleCreatePerson))
	mux.HandleFunc("POST /people/{id}/delete", s.withToken(s.handleDeletePerson))
	mux.HandleFunc("POST /people/{id}/cycle", s.withToken(s.handleUpdatePersonCycle))
	mux.HandleFunc("POST /people/{id}/markers", s.withToken(s.handleAddDayMarker))
	mux.HandleFunc("POST /people/{id}/markers/{markerID}/delete", s.withToken(s.handleDeleteDayMarker))

	mux.HandleFunc("GET /api/state", s.handleAPIState)
	mux.HandleFunc("GET /api/events", s.handleAPIEvents)
	mux.HandleFunc("GET /api/events/count", s.handleAPIEventCount)
	mux.HandleFunc("POST /api/events/read-all", s.withToken(s.handleAPIEventsReadAll))
	mux.HandleFunc("POST /api/events/{id}/read", s.withToken(s.handleAPIEventRead))
	// Older clients still call the notification paths.
	mux.HandleFunc("GET /api/notifications", s.handleAPIEvents)
	mux.HandleFunc("GET /api/notifications/count", s.handleAPIEventCount)
	mux.HandleFunc("POST /api/notifications/read-all", s.withToken(s.handleAPIEventsReadAll))
	mux.HandleFunc("POST /api/notifications/{id}/read", s.withToken(s.handleAPIEventRead))
	mux.HandleFunc("GET /api/people/{id}/routines", s.handleAPIRoutines)
	mux.HandleFunc("GET /api/people/{id}/predictions", s.handleAPIPredictions)
	mux.HandleFunc("POST /api/devices/{mac}", s.withToken(s.handleAPIAssignDevice))
	mux.HandleFunc("POST /api/people", s.withToken(s.handleAPICreatePerson))
	mux.HandleFunc("POST /api/people/{id}/markers", s.withToken(s.handleAPIAddDayMarker))
	mux.HandleFunc("DELETE /api/people/{id}/markers/{markerID}", s.withToken(s.handleAPIDeleteDayMarker))

	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /metrics", s.handleMetrics)
	return logRequests(s.log, mux)
}

func (s *Server) withToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.APIToken != "" {
			got := r.Header.Get("Authorization")
			got = strings.TrimPrefix(got, "Bearer ")
			if got == "" {
				got = r.URL.Query().Get("token")
			}
			if got != s.cfg.APIToken {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		next(w, r)
	}
}

func (s *Server) render(w http.ResponseWriter, page string, data any) {
	t, ok := s.tmpl[page]
	if !ok {
		http.Error(w, "unknown page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := t.ExecuteTemplate(w, "layout", data); err != nil {
		s.log.Error("render", "page", page, "err", err)
	}
}

func (s *Server) clock(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.In(s.loc).Format("15:04")
}

func (s *Server) date(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.In(s.loc).Format("Mon 2 Jan")
}

func (s *Server) weekday(t time.Time) string {
	return t.In(s.loc).Format("Mon")
}

func (s *Server) rel(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	if d < 0 {
		d = -d
	}
	return durText(d) + " ago"
}

func durText(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	d = d.Round(time.Minute)
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}

func initial(name string) string {
	for _, r := range name {
		return strings.ToUpper(string(r))
	}
	return "?"
}

func shortText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "\u2026"
}

func humanKind(kind string) string {
	switch kind {
	case "":
		return "unknown"
	case "console":
		return "gaming console"
	case "nas":
		return "NAS"
	case "tv":
		return "TV"
	case "iot":
		return "IoT"
	default:
		return kind
	}
}

func logRequests(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if strings.HasPrefix(r.URL.Path, "/static/") {
			return
		}
		log.Debug("http", "method", r.Method, "path", r.URL.Path, "dur", time.Since(start).Round(time.Millisecond))
	})
}

// writeJSON writes v as JSON.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
