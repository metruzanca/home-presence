package notify

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"home-presence/internal/routines"
	"home-presence/internal/store"
)

func TestQuietWindow(t *testing.T) {
	q, err := parseQuiet("22:00-07:00")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]bool{
		"21:59": false,
		"22:00": true,
		"23:30": true,
		"00:00": true,
		"06:59": true,
		"07:00": false,
		"12:00": false,
	}
	for hhmm, want := range cases {
		tm, _ := time.Parse("15:04", hhmm)
		if got := q.contains(tm); got != want {
			t.Fatalf("contains(%s) = %v, want %v", hhmm, got, want)
		}
	}
	if _, err := parseQuiet("22:00"); err == nil {
		t.Fatal("expected a malformed window error")
	}
}

func TestStableDevice(t *testing.T) {
	if !isRandomMAC("f6:8c:cf:bb:0e:fb") {
		t.Fatal("a locally administered MAC should be treated as random")
	}
	if isRandomMAC("00:1a:2b:3c:4d:5e") {
		t.Fatal("a globally administered MAC should be stable")
	}
	if !isRandomMAC("nope") {
		t.Fatal("an unparsable MAC should be treated as random")
	}

	cases := []struct {
		dev  store.Device
		want string
		ok   bool
	}{
		{store.Device{Name: "", Hostname: "Mac", MAC: "00:1a:2b:3c:4d:5e"}, "Mac", true},
		{store.Device{Name: "unknown_aa:bb", Hostname: "", MAC: "00:1a:2b:3c:4d:5e"}, "", false},
		{store.Device{Name: "00:1A:2B:3C:4D:5E", MAC: "00:1a:2b:3c:4d:5e"}, "", false},
		{store.Device{Name: "192.168.1.5", MAC: "00:1a:2b:3c:4d:5e"}, "", false},
		{store.Device{Name: "Living Room TV", MAC: "00:1a:2b:3c:4d:5e"}, "Living Room TV", true},
	}
	for _, c := range cases {
		got, ok := stableName(c.dev)
		if got != c.want || ok != c.ok {
			t.Fatalf("stableName(%+v) = %q,%v want %q,%v", c.dev, got, ok, c.want, c.ok)
		}
	}
}

func TestOnlyNotifiesForOtherPeopleWhileRecipientAway(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	loc := time.UTC
	now := time.Now().In(loc).Truncate(time.Second)

	sam, _ := st.CreatePerson("Sam", "sam", "#fff")
	jen, _ := st.CreatePerson("Jen", "jen", "#fff")
	kid, _ := st.CreatePerson("Kid", "kid", "#fff")

	// Sam is away, Jen leaves, Kid leaves.
	if err := st.InsertPersonIntervals(sam.ID, []store.Interval{{Start: now.Add(-2 * time.Hour), State: false}}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertPersonIntervals(jen.ID, []store.Interval{{Start: now.Add(-time.Hour), State: false}}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertPersonIntervals(kid.ID, []store.Interval{{Start: now.Add(-time.Hour), State: false}}); err != nil {
		t.Fatal(err)
	}

	engine := routines.New(st, loc, 20*time.Minute)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	n, err := New(st, engine, loc, "Sam", "", 15*time.Minute, true, true, log)
	if err != nil {
		t.Fatal(err)
	}

	n.OnPersonChange(jen.ID, false, now)
	list, err := st.Notifications(10, false)
	if err != nil || len(list) != 1 || list[0].Kind != "left" {
		t.Fatalf("expected Jen left notification, got %+v err=%v", list, err)
	}

	// Sam is the recipient: his own events never notify.
	n.OnPersonChange(sam.ID, false, now)
	if list, _ = st.Notifications(10, false); len(list) != 1 {
		t.Fatalf("recipient event created a notification: %+v", list)
	}

	// Sam comes home. Kid leaving should not notify.
	if err := st.InsertPersonIntervals(sam.ID, []store.Interval{{Start: now, State: true}}); err != nil {
		t.Fatal(err)
	}
	n.OnPersonChange(kid.ID, false, now.Add(30*time.Minute))
	if list, _ = st.Notifications(10, false); len(list) != 1 {
		t.Fatalf("notification while recipient home: %+v", list)
	}
}
