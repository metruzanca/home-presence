package notify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"home-presence/internal/store"
)

type capturedRequest struct {
	path     string
	title    string
	priority string
	tags     string
	click    string
	auth     string
	body     string
}

func TestPublisherRoutesEventsToTopics(t *testing.T) {
	st := testStore(t)
	now := time.Now().Truncate(time.Second)
	sam, err := st.CreatePerson("Sam", "sam", "#fff")
	if err != nil {
		t.Fatal(err)
	}
	add := func(key, kind, body, priority string, personID *int64) {
		if _, err := st.AddEvent(store.Event{
			EventKey: key, Kind: kind, PersonID: personID, Title: key, Body: body,
			URL: "/person/1", Priority: priority, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add("arrived:1:1", "arrived", "Sam arrived", "default", &sam.ID)
	add("late:1:2", "late", "Sam is late", "high", &sam.ID)
	add("new:aa", "new_device", "New device", "default", nil)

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
			path: r.URL.Path, title: r.Header.Get("Title"), priority: r.Header.Get("Priority"),
			tags: r.Header.Get("Tags"), click: r.Header.Get("Click"), auth: auth, body: string(body),
		})
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	pub := NewPublisher(st, PublisherConfig{
		URL: srv.URL, TopicPrefix: "home", User: "home", Password: "secret",
		DashboardURL: "http://dashboard", Interval: time.Second,
	}, testLogger())
	if pub == nil {
		t.Fatal("publisher should be configured")
	}
	pub.publish(context.Background())

	mu.Lock()
	requests := append([]capturedRequest(nil), got...)
	mu.Unlock()
	if len(requests) != 5 {
		t.Fatalf("requests = %d, want 5: %+v", len(requests), requests)
	}
	byPath := map[string][]capturedRequest{}
	for _, req := range requests {
		byPath[req.path] = append(byPath[req.path], req)
	}
	if len(byPath["/home-all"]) != 2 {
		t.Fatalf("home-all requests = %+v", byPath["/home-all"])
	}
	if len(byPath["/home-sam"]) != 2 {
		t.Fatalf("home-sam requests = %+v", byPath["/home-sam"])
	}
	if len(byPath["/home-new"]) != 1 {
		t.Fatalf("home-new requests = %+v", byPath["/home-new"])
	}
	for _, req := range requests {
		if req.auth != "home:secret" {
			t.Fatalf("auth = %q", req.auth)
		}
	}
	for _, req := range byPath["/home-sam"] {
		if req.title == "late:1:2" {
			if req.priority != "high" || req.tags != "warning" {
				t.Fatalf("late headers: %+v", req)
			}
			if req.click != "http://dashboard/person/1" {
				t.Fatalf("late click = %q", req.click)
			}
		}
	}
	if pending, _ := st.PendingEvents(10, true); len(pending) != 0 {
		t.Fatalf("pending after push = %+v", pending)
	}
}

func TestPublisherSkipsEarlyUntilEnabled(t *testing.T) {
	st := testStore(t)
	now := time.Now().Truncate(time.Second)
	sam, _ := st.CreatePerson("Sam", "sam", "#fff")
	if _, err := st.AddEvent(store.Event{
		EventKey: "late:1:early", Kind: "late", PersonID: &sam.ID, Title: "Early late",
		Body: "body", URL: "/person/1", Priority: "high", Early: true, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	pub := NewPublisher(st, PublisherConfig{URL: srv.URL, TopicPrefix: "home"}, testLogger())
	pub.publish(context.Background())
	if pending, _ := st.PendingEvents(10, true); len(pending) != 1 || pending[0].PushedAt != nil {
		t.Fatalf("early event should remain pending: %+v", pending)
	}
	mu.Lock()
	if len(paths) != 0 {
		mu.Unlock()
		t.Fatalf("early event was published: %+v", paths)
	}
	mu.Unlock()

	pub = NewPublisher(st, PublisherConfig{URL: srv.URL, TopicPrefix: "home", Early: true}, testLogger())
	pub.publish(context.Background())
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 1 || paths[0] != "/home-sam" {
		t.Fatalf("paths = %+v", paths)
	}
	if pending, _ := st.PendingEvents(10, true); len(pending) != 0 {
		t.Fatalf("early event should be pushed: %+v", pending)
	}
}

func TestPublisherRequiresURL(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if p := NewPublisher(st, PublisherConfig{TopicPrefix: "home"}, testLogger()); p != nil {
		t.Fatal("publisher without a URL should be nil")
	}
}

func TestPersonTopic(t *testing.T) {
	cases := map[string]string{
		"Sam":        "home-sam",
		"Mary Jane":  "home-mary-jane",
		"  O'Brien ": "home-o-brien",
		"All":        "home-person-7",
		"New":        "home-person-7",
	}
	for name, want := range cases {
		if got := personTopic("home", name, 7); got != want {
			t.Fatalf("personTopic(%q) = %q, want %q", name, got, want)
		}
	}
}
