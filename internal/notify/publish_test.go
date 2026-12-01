package notify

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"home-presence/internal/store"
)

type capturedRequest struct {
	title    string
	priority string
	tags     string
	click    string
	auth     string
	body     string
}

func TestPublisherSendsNormalAndSkipsQuietAndEarly(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().Truncate(time.Second)

	if _, err := st.AddNotification(store.Notification{
		EventKey: "late:2:1", Kind: "late", Title: "Jen is late", Body: "Expected 17:40",
		URL: "/person/2", Priority: "high", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNotification(store.Notification{
		EventKey: "left:2:2", Kind: "left", Title: "Quiet left", Body: "quiet",
		URL: "/person/2", Priority: "low", Quiet: true, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNotification(store.Notification{
		EventKey: "late:2:3", Kind: "late", Title: "Early late", Body: "early",
		URL: "/person/2", Priority: "high", Early: true, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var got []capturedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		auth := ""
		if user, pass, ok := r.BasicAuth(); ok {
			auth = user + ":" + pass
		}
		mu.Lock()
		got = append(got, capturedRequest{
			title: r.Header.Get("Title"), priority: r.Header.Get("Priority"),
			tags: r.Header.Get("Tags"), click: r.Header.Get("Click"),
			auth: auth, body: string(body),
		})
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pub := NewPublisher(st, PublisherConfig{
		URL: srv.URL, Topic: "home-sam", User: "home", Password: "secret",
		DashboardURL: "http://dashboard", Interval: time.Second,
	}, log)
	if pub == nil {
		t.Fatal("publisher should be configured")
	}
	pub.publish(context.Background())

	mu.Lock()
	if len(got) != 1 {
		mu.Unlock()
		t.Fatalf("requests = %d, want 1: %+v", len(got), got)
	}
	req := got[0]
	mu.Unlock()
	if req.title != "Jen is late" || req.priority != "high" || req.tags != "warning" {
		t.Fatalf("unexpected headers: %+v", req)
	}
	if req.click != "http://dashboard/person/2" {
		t.Fatalf("click = %q", req.click)
	}
	if req.auth != "home:secret" {
		t.Fatalf("auth = %q", req.auth)
	}
	if req.body != "Expected 17:40" {
		t.Fatalf("body = %q", req.body)
	}

	// The normal row is marked; quiet and early remain unsent.
	pending, _ := st.PendingNotifications(10, false)
	if len(pending) != 0 {
		t.Fatalf("pending after push = %+v", pending)
	}
	withEarly, _ := st.PendingNotifications(10, true)
	if len(withEarly) != 1 || !withEarly[0].Early {
		t.Fatalf("early pending = %+v", withEarly)
	}

	// Enabling early delivery sends the early row.
	pub = NewPublisher(st, PublisherConfig{
		URL: srv.URL, Topic: "home-sam", User: "home", Password: "secret",
		DashboardURL: "http://dashboard", Early: true, Interval: time.Second,
	}, log)
	pub.publish(context.Background())
	mu.Lock()
	count := len(got)
	mu.Unlock()
	if count != 2 {
		t.Fatalf("requests after early = %d, want 2", count)
	}
	if left, _ := st.PendingNotifications(10, true); len(left) != 0 {
		t.Fatalf("early row should be pushed: %+v", left)
	}
}

func TestPublisherRequiresTopic(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if p := NewPublisher(st, PublisherConfig{URL: "http://x", Password: "p"}, log); p != nil {
		t.Fatal("publisher without a topic should be nil")
	}
	if p := NewPublisher(st, PublisherConfig{Topic: "t", Password: "p"}, log); p != nil {
		t.Fatal("publisher without a URL should be nil")
	}
}
