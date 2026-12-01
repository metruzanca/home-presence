// Package config loads runtime configuration from the environment.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the full runtime configuration.
type Config struct {
	HTTPAddr string
	DBPath   string
	APIToken string

	RouterURL      string
	RouterPassword string
	RouterUser     string
	RouterCertName string
	RouterCACert   string
	RouterInsecure bool

	PollInterval time.Duration
	GraceOff     time.Duration
	MinEpisode   time.Duration
	HistoryDays  int
	Location     *time.Location

	// DevMock replaces the router with a synthetic source. DevSeed also writes
	// eight weeks of synthetic history so the dashboard has something to show.
	DevMock bool
	DevSeed bool

	// Events and predictive notifications.
	LateWindow       time.Duration
	ReturnSoonLead   time.Duration
	NotifyEarlyLate  bool
	NotifyNewDevices bool
	DashboardURL     string

	// Optional ntfy push delivery.
	NtfyURL         string
	NtfyTopicPrefix string
	NtfyUser        string
	NtfyPassword    string
	NtfyEarly       bool
	NtfyInterval    time.Duration

	LogLevel string
}

// Load reads configuration from the environment, applying defaults.
func Load() (*Config, error) {
	c := &Config{
		HTTPAddr:       env("HTTP_ADDR", "0.0.0.0:8080"),
		DBPath:         env("DB_PATH", "data/tracker.db"),
		APIToken:       env("API_TOKEN", ""),
		RouterURL:      env("ROUTER_URL", "https://192.168.1.1"),
		RouterUser:     env("ROUTER_USER", "admin"),
		RouterCertName: env("ROUTER_CERT_NAME", env("ROUTER_TLS_SNI", "mynetworksettings.com")),
		RouterCACert:   env("ROUTER_CA_CERT", ""),
		RouterInsecure: envBool("ROUTER_INSECURE_TLS", false),
		PollInterval:   envDuration("POLL_INTERVAL", 30*time.Second),
		GraceOff:       envDuration("GRACE_OFF", 5*time.Minute),
		MinEpisode:     envDuration("MIN_EPISODE", 20*time.Minute),
		HistoryDays:    envInt("HISTORY_DAYS", 120),
		LogLevel:       env("LOG_LEVEL", "info"),
		DevMock:        envBool("DEV_MOCK", false),
		DevSeed:        envBool("DEV_SEED", false),

		LateWindow:       envDuration("LATE_WINDOW", envDuration("LATE_AFTER", 15*time.Minute)),
		ReturnSoonLead:   envDuration("RETURN_SOON_LEAD", 15*time.Minute),
		NotifyEarlyLate:  envBool("NOTIFY_EARLY_LATE", true),
		NotifyNewDevices: envBool("NOTIFY_NEW_DEVICES", true),
		DashboardURL:     env("DASHBOARD_URL", ""),

		NtfyURL:         env("NTFY_URL", ""),
		NtfyTopicPrefix: env("NTFY_TOPIC_PREFIX", "home"),
		NtfyUser:        env("NTFY_USER", ""),
		NtfyEarly:       envBool("NTFY_EARLY", false),
		NtfyInterval:    envDuration("NTFY_INTERVAL", 10*time.Second),
	}
	c.NtfyPassword = os.Getenv("NTFY_PASSWORD")
	if file := os.Getenv("NTFY_PASSWORD_FILE"); file != "" && c.NtfyPassword == "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read NTFY_PASSWORD_FILE: %w", err)
		}
		c.NtfyPassword = strings.TrimSpace(string(b))
	}

	c.RouterPassword = os.Getenv("ROUTER_PASSWORD")
	if file := os.Getenv("ROUTER_PASSWORD_FILE"); file != "" && c.RouterPassword == "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read ROUTER_PASSWORD_FILE: %w", err)
		}
		c.RouterPassword = strings.TrimSpace(string(b))
	}

	loc, err := time.LoadLocation(env("TZ", "UTC"))
	if err != nil {
		return nil, fmt.Errorf("load TZ: %w", err)
	}
	c.Location = loc

	if c.PollInterval < 5*time.Second {
		return nil, fmt.Errorf("POLL_INTERVAL must be at least 5s")
	}
	if c.LateWindow < 0 {
		c.LateWindow = 0
	}
	if c.ReturnSoonLead < 0 {
		c.ReturnSoonLead = 0
	}
	if c.NtfyInterval < time.Second {
		c.NtfyInterval = 10 * time.Second
	}
	return c, nil
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func envInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func envDuration(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def
	}
	return d
}
