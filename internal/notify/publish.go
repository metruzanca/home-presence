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
	TopicPrefix  string
	User         string
	Password     string
	DashboardURL string
	Early        bool
	Interval     time.Duration
}

// Publisher sends pending events to ntfy. A nil Publisher does nothing.
type Publisher struct {
	st     *store.Store
	cfg    PublisherConfig
	log    *slog.Logger
	client *http.Client
}

// NewPublisher returns nil when ntfy is not configured.
func NewPublisher(st *store.Store, cfg PublisherConfig, log *slog.Logger) *Publisher {
	if strings.TrimSpace(cfg.URL) == "" {
		return nil
	}
	cfg.TopicPrefix = strings.Trim(strings.TrimSpace(cfg.TopicPrefix), "-")
	if cfg.TopicPrefix == "" {
		cfg.TopicPrefix = "home"
	}
	if cfg.Interval < time.Second {
		cfg.Interval = 10 * time.Second
	}
	return &Publisher{
		st: st, cfg: cfg, log: log,
		client: &http.Client{Timeout: 10 * time.Second},
	}
}

// Run delivers pending events until the context is cancelled.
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
	list, err := p.st.PendingEvents(50, p.cfg.Early)
	if err != nil {
		p.log.Warn("ntfy pending", "err", err)
		return
	}
	for _, e := range list {
		targets := p.topics(e)
		if len(targets) == 0 {
			continue
		}
		failed := false
		for _, topic := range targets {
			if err := p.send(ctx, topic, e); err != nil {
				p.log.Warn("ntfy publish", "id", e.ID, "kind", e.Kind, "topic", topic, "err", err)
				failed = true
				break
			}
		}
		if failed {
			// Retry the whole event next time. A topic that already accepted it
			// may receive a duplicate, which is acceptable for these alerts.
			continue
		}
		if err := p.st.MarkEventPushed(e.ID, time.Now()); err != nil {
			p.log.Warn("ntfy mark pushed", "id", e.ID, "err", err)
			continue
		}
		p.log.Info("ntfy pushed", "id", e.ID, "kind", e.Kind, "topics", strings.Join(targets, ","))
	}
}

// topics returns the ntfy topics for an event. Late events deliberately stay
// out of the household-wide topic.
func (p *Publisher) topics(e store.Event) []string {
	prefix := p.cfg.TopicPrefix
	person := ""
	if e.PersonID != nil {
		person = personTopic(prefix, e.PersonName, *e.PersonID)
	}
	var out []string
	add := func(topic string) {
		if topic == "" {
			return
		}
		for _, existing := range out {
			if existing == topic {
				return
			}
		}
		out = append(out, topic)
	}
	switch e.Kind {
	case "new_device":
		add(prefix + "-all")
		add(prefix + "-new")
	case "late":
		add(person)
	default:
		add(prefix + "-all")
		add(person)
	}
	return out
}

func personTopic(prefix, name string, id int64) string {
	slug := topicSlug(name)
	if slug == "" || slug == "all" || slug == "new" {
		slug = fmt.Sprintf("person-%d", id)
	}
	return prefix + "-" + slug
}

func topicSlug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

func (p *Publisher) send(ctx context.Context, topic string, e store.Event) error {
	target := strings.TrimRight(p.cfg.URL, "/") + "/" + url.PathEscape(topic)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(e.Body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set("Title", e.Title)
	req.Header.Set("Priority", ntfyPriority(e.Priority))
	if tags := ntfyTags(e.Kind); tags != "" {
		req.Header.Set("Tags", tags)
	}
	if p.cfg.DashboardURL != "" && e.URL != "" {
		req.Header.Set("Click", strings.TrimRight(p.cfg.DashboardURL, "/")+e.URL)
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
	case "return_soon":
		return "clock"
	case "late":
		return "warning"
	case "new_device":
		return "new"
	default:
		return ""
	}
}
