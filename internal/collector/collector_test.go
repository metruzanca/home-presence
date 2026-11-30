package collector

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"home-presence/internal/router"
	"home-presence/internal/store"
)

type fakeSource struct {
	snap *router.Snapshot
}

func (f *fakeSource) Snapshot(ctx context.Context) (*router.Snapshot, error) { return f.snap, nil }

func TestPollAppliesPresence(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().Truncate(time.Second)
	p, err := st.CreatePerson("Alice", "alice", "#fff")
	if err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{snap: snapshot(now, true)}
	col := New(src, st, time.Second, 0, slog.New(slog.NewTextHandler(io.Discard, nil)))

	var events []struct {
		id   int64
		home bool
	}
	col.SetHooks(Hooks{OnPersonChange: func(id int64, home bool, at time.Time) {
		events = append(events, struct {
			id   int64
			home bool
		}{id, home})
	}})

	if err := col.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Assign after the first poll so the device exists, then poll again.
	if err := st.SetDeviceOwner("aa:00:00:00:00:01", &p.ID, "phone", false); err != nil {
		t.Fatal(err)
	}
	if err := col.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 || !events[len(events)-1].home {
		t.Fatalf("expected an arrival event, got %+v", events)
	}

	src.snap = snapshot(now.Add(10*time.Minute), false)
	if err := col.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(events) < 2 || events[len(events)-1].home {
		t.Fatalf("expected a departure event, got %+v", events)
	}
}

func snapshot(at time.Time, online bool) *router.Snapshot {
	return &router.Snapshot{
		TakenAt: at,
		Devices: []router.Device{{MAC: "aa:00:00:00:00:01", Name: "Phone", Hostname: "phone"}},
		Stations: map[string]router.Station{
			"aa:00:00:00:00:01": {MAC: "aa:00:00:00:00:01", Online: online, Band: "5G", Signal: -50},
		},
	}
}

func TestUnseenOfflineDevicesStayHidden(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().Truncate(time.Second)
	src := &fakeSource{snap: snapshot(now, false)}
	col := New(src, st, time.Second, 0, slog.New(slog.NewTextHandler(io.Discard, nil)))

	if err := col.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if devs, _ := st.Devices(); len(devs) != 0 {
		t.Fatalf("offline unseen device was stored: %+v", devs)
	}

	// Once online, it appears.
	src.snap = snapshot(now, true)
	if err := col.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	devs, _ := st.Devices()
	if len(devs) != 1 || !devs[0].Online {
		t.Fatalf("seen device missing: %+v", devs)
	}

	// A new offline device stays hidden.
	src.snap.Devices = append(src.snap.Devices, router.Device{MAC: "aa:00:00:00:00:02", Name: "Offline"})
	if err := col.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if devs, _ := st.Devices(); len(devs) != 1 {
		t.Fatalf("unseen offline device appeared: %+v", devs)
	}

	// A device seen before stays in the list after it goes offline.
	src.snap = snapshot(now.Add(10*time.Minute), false)
	if err := col.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	devs, _ = st.Devices()
	if len(devs) != 1 || devs[0].Online {
		t.Fatalf("seen device should stay listed as offline: %+v", devs)
	}
}

func TestNewDeviceHookSkipsFirstPoll(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().Truncate(time.Second)
	src := &fakeSource{snap: snapshot(now, true)}
	col := New(src, st, time.Second, 0, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var seen []string
	col.SetHooks(Hooks{OnNewDevice: func(mac string) { seen = append(seen, mac) }})

	if err := col.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 0 {
		t.Fatalf("first poll must not notify: %v", seen)
	}
	if err := col.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 0 {
		t.Fatalf("existing device notified: %v", seen)
	}

	src.snap = snapshot(now.Add(2*time.Minute), true)
	src.snap.Devices = append(src.snap.Devices, router.Device{MAC: "aa:00:00:00:00:02", Name: "New"})
	src.snap.Stations["aa:00:00:00:00:02"] = router.Station{MAC: "aa:00:00:00:00:02", Online: true}
	if err := col.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "aa:00:00:00:00:02" {
		t.Fatalf("new device hook = %v", seen)
	}
}
