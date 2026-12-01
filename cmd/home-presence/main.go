// Command home-presence tracks home presence from a Verizon CR1000A router,
// learns weekly routines, and predicts when people come home.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	_ "time/tzdata"

	"home-presence/internal/collector"
	"home-presence/internal/config"
	"home-presence/internal/devseed"
	"home-presence/internal/notify"
	"home-presence/internal/router"
	"home-presence/internal/routines"
	"home-presence/internal/store"
	"home-presence/internal/web"
)

func main() {
	health := flag.Bool("health", false, "check the local /healthz endpoint and exit")
	probe := flag.Bool("probe", false, "test router reachability, TLS, and login state, then exit")
	flag.Parse()
	if *health {
		if err := healthCheck(); err != nil {
			fmt.Fprintln(os.Stderr, "unhealthy:", err)
			os.Exit(1)
		}
		return
	}
	if *probe {
		if err := probeRouter(); err != nil {
			fmt.Fprintln(os.Stderr, "probe failed:", err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func probeRouter() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	rc, err := router.New(router.Config{
		BaseURL:   cfg.RouterURL,
		Username:  cfg.RouterUser,
		Password:  cfg.RouterPassword,
		CertName:  cfg.RouterCertName,
		Insecure:  cfg.RouterInsecure,
		CACertPEM: readCA(cfg),
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	info, err := rc.Probe(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("router reachable at %s with TLS verification\n", cfg.RouterURL)
	fmt.Printf("login state: %v wizard: %v\n", info["islogin"], info["wizard"])
	if token, ok := info["loginToken"].(string); ok && token != "" {
		fmt.Printf("login token available (%d chars)\n", len(token))
	}
	return nil
}

func readCA(cfg *config.Config) []byte {
	if cfg.RouterCACert == "" {
		return nil
	}
	b, err := os.ReadFile(cfg.RouterCACert)
	if err != nil {
		fmt.Fprintln(os.Stderr, "warning: read ROUTER_CA_CERT:", err)
		return nil
	}
	return b
}

func healthCheck() error {
	addr := os.Getenv("HTTP_ADDR")
	if addr == "" {
		addr = "0.0.0.0:8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	url := fmt.Sprintf("http://%s:%s/healthz", host, port)
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s returned %d", url, resp.StatusCode)
	}
	return nil
}

func run() error {
	// Presence data and the SQLite session cookie should not be world-readable.
	syscall.Umask(0o077)

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if !cfg.DevMock && cfg.RouterPassword == "" {
		return fmt.Errorf("ROUTER_PASSWORD or ROUTER_PASSWORD_FILE is required")
	}
	log := newLogger(cfg.LogLevel)

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	if cfg.DevSeed {
		if err := devseed.Ensure(st, cfg.Location, time.Now()); err != nil {
			return fmt.Errorf("seed demo data: %w", err)
		}
		log.Info("demo history ready")
	}

	src, err := buildSource(cfg, st, log)
	if err != nil {
		return err
	}

	engine := routines.New(st, cfg.Location, cfg.MinEpisode)

	var notifier *notify.Notifier
	if cfg.NotifyRecipient == "" {
		log.Info("notifications disabled", "reason", "NOTIFY_RECIPIENT not set")
	} else {
		n, err := notify.New(st, engine, cfg.Location, cfg.NotifyRecipient, cfg.QuietHours,
			cfg.LateAfter, cfg.NotifyEarlyLate, cfg.NotifyNewDevices, log)
		if err != nil {
			log.Warn("notifications disabled", "err", err)
		} else {
			notifier = n
			log.Info("notifications enabled", "recipient", n.RecipientName(), "quiet_hours", cfg.QuietHours)
		}
	}

	publisher := notify.NewPublisher(st, notify.PublisherConfig{
		URL: cfg.NtfyURL, Topic: cfg.NtfyTopic, User: cfg.NtfyUser,
		Password: cfg.NtfyPassword, DashboardURL: cfg.DashboardURL,
		Early: cfg.NtfyEarly, Interval: cfg.NtfyInterval,
	}, log)
	if publisher != nil {
		log.Info("ntfy publisher enabled", "url", cfg.NtfyURL, "topic", cfg.NtfyTopic)
	} else if cfg.NtfyURL != "" || cfg.NtfyTopic != "" {
		log.Warn("ntfy publisher disabled", "reason", "NTFY_URL and NTFY_TOPIC are both required")
	}

	col := collector.New(src, st, cfg.PollInterval, cfg.GraceOff, log)
	col.SetHooks(collector.Hooks{
		OnPersonChange: func(personID int64, home bool, at time.Time) {
			engine.Invalidate(personID)
			if home {
				if err := engine.ResolveReturn(personID, at); err != nil {
					log.Warn("resolve prediction", "person", personID, "err", err)
				}
				log.Info("person arrived", "person", personID)
			} else {
				log.Info("person left", "person", personID)
				if err := engine.RecordAwayPrediction(personID, at); err != nil {
					log.Warn("record prediction", "person", personID, "err", err)
				}
			}
			if notifier != nil {
				notifier.OnPersonChange(personID, home, at)
			}
		},
		OnPoll: func() {
			if notifier != nil {
				notifier.CheckLate(time.Now())
			}
		},
		OnNewDevice: func(mac string) {
			if notifier != nil {
				notifier.OnNewDevice(mac)
			}
		},
	})

	srv, err := web.New(st, engine, col, cfg, log)
	if err != nil {
		return fmt.Errorf("web: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go col.Run(ctx)
	if publisher != nil {
		go publisher.Run(ctx)
	}
	go pruneLoop(ctx, st, cfg, log)

	httpSrv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.HTTPAddr, "tz", cfg.Location.String(), "poll", cfg.PollInterval)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case err := <-errCh:
		return err
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutdownCtx)
}

func pruneLoop(ctx context.Context, st *store.Store, cfg *config.Config, log *slog.Logger) {
	prune := func() {
		cutoff := time.Now().AddDate(0, 0, -cfg.HistoryDays)
		if err := st.Prune(cutoff); err != nil {
			log.Warn("prune", "err", err)
		}
	}
	prune()
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			prune()
		}
	}
}

func buildSource(cfg *config.Config, st *store.Store, log *slog.Logger) (collector.Source, error) {
	if cfg.DevMock {
		log.Warn("DEV_MOCK is on: using synthetic router data")
		return devseed.NewMock(cfg.Location), nil
	}
	rc, err := router.New(router.Config{
		BaseURL:   cfg.RouterURL,
		Username:  cfg.RouterUser,
		Password:  cfg.RouterPassword,
		CertName:  cfg.RouterCertName,
		Insecure:  cfg.RouterInsecure,
		CACertPEM: readCA(cfg),
	})
	if err != nil {
		return nil, err
	}
	rc.SetLogger(log)
	if session, _ := st.KVGet("router.session"); session != "" {
		rc.SetSession(session)
	}
	rc.OnSession(func(v string) {
		if err := st.KVSet("router.session", v); err != nil {
			log.Warn("persist router session", "err", err)
		}
	})
	return rc, nil
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	h := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: lvl})
	log := slog.New(h)
	slog.SetDefault(log)
	return log
}
