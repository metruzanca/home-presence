package notify

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"home-presence/internal/store"
)

// PublisherConfig points the publisher at an ntfy server.
type PublisherConfig struct {
	URL          string
	Topic        string
	User         string
	Password     string
	DashboardURL string
	Early        bool
	Interval     time.Duration
}

// Publisher sends pending notifications to ntfy. A nil Publisher does nothing.
type Publisher struct {
	st     *store.Store
	cfg    PublisherConfig
	log    *slog.Logger
	client *http.Client
}

// NewPublisher returns nil when ntfy is not configured.
func NewPublisher(st *store.Store, cfg PublisherConfig, log *slog.Logger) *Publisher {
	if strings.TrimSpace(cfg.URL) == "" || strings.TrimSpace(cfg.Topic) == "" {
		return nil
	}
	if cfg.Interval < time.Second {
		cfg.Interval = 10 * time.Second
	}
	return &Publisher{
		st: st, cfg: cfg, log: log,
		client: &http.Client{Timeout: 10 * time.Second},
	}
}

// Run delivers pending notifications until the context is cancelled.
func (p *Publisher) Run(ctx context.Context) {
	if p == nil {
		return
	}
	p.publish(ctx)
	t := time.NewTicker(p.cfg.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.publish(ctx)
		}
	}
}

func (p *Publisher) publish(ctx context.Context) {
	if p == nil {
		return
	}
	list, err := p.st.PendingNotifications(50, p.cfg.Early)
	if err != nil {
		p.log.Warn("ntfy pending", "err", err)
		return
	}
	for _, n := range list {
		if err := p.send(ctx, n); err != nil {
			p.log.Warn("ntfy publish", "id", n.ID, "kind", n.Kind, "err", err)
			continue
		}
		if err := p.st.MarkNotificationPushed(n.ID, time.Now()); err != nil {
			p.log.Warn("ntfy mark pushed", "id", n.ID, "err", err)
			continue
		}
		p.log.Info("ntfy pushed", "id", n.ID, "kind", n.Kind)
	}
}

func (p *Publisher) send(ctx context.Context, n store.Notification) error {
	target := strings.TrimRight(p.cfg.URL, "/") + "/" + url.PathEscape(p.cfg.Topic)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(n.Body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set("Title", n.Title)
	req.Header.Set("Priority", ntfyPriority(n.Priority))
	if tags := ntfyTags(n.Kind); tags != "" {
		req.Header.Set("Tags", tags)
	}
	if p.cfg.DashboardURL != "" && n.URL != "" {
		req.Header.Set("Click", strings.TrimRight(p.cfg.DashboardURL, "/")+n.URL)
	}
	if p.cfg.User != "" {
		req.SetBasicAuth(p.cfg.User, p.cfg.Password)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("ntfy status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func ntfyPriority(priority string) string {
	switch strings.ToLower(priority) {
	case "high", "urgent", "max":
		return "high"
	case "low", "min":
		return "low"
	default:
		return "default"
	}
}

func ntfyTags(kind string) string {
	switch kind {
	case "arrived":
		return "house"
	case "left":
		return "wave"
	case "late":
		return "warning"
	case "new_device":
		return "new"
	default:
		return ""
	}
}
