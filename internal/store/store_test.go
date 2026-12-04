package store

import (
	"path/filepath"
	"testing"
	"time"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestDeviceStateTransitions(t *testing.T) {
	s := openTest(t)
	now := time.Now().Add(-time.Hour).Truncate(time.Second)

	if err := s.UpsertDevice(DeviceMeta{MAC: "aa:bb:cc:dd:ee:ff", Name: "Phone"}, now); err != nil {
		t.Fatal(err)
	}

	changed, err := s.UpdateDeviceState("aa:bb:cc:dd:ee:ff", true, now, 5*time.Minute)
	if err != nil || !changed {
		t.Fatalf("first online: changed=%v err=%v", changed, err)
	}
	dev, err := s.Device("aa:bb:cc:dd:ee:ff")
	if err != nil {
		t.Fatal(err)
	}
	if !dev.Online {
		t.Fatal("device should be online")
	}

	// One minute offline is inside the grace period: nothing changes.
	changed, err = s.UpdateDeviceState("aa:bb:cc:dd:ee:ff", false, now.Add(time.Minute), 5*time.Minute)
	if err != nil || changed {
		t.Fatalf("within grace: changed=%v err=%v", changed, err)
	}

	// Six minutes offline: away, and the interval starts at the last online poll.
	changed, err = s.UpdateDeviceState("aa:bb:cc:dd:ee:ff", false, now.Add(6*time.Minute), 5*time.Minute)
	if err != nil || !changed {
		t.Fatalf("past grace: changed=%v err=%v", changed, err)
	}

	rows, err := s.db.Query(`SELECT online, start_ts, end_ts FROM device_intervals ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []struct {
		online int
		start  int64
		end    *int64
	}
	for rows.Next() {
		var r struct {
			online int
			start  int64
			end    *int64
		}
		if err := rows.Scan(&r.online, &r.start, &r.end); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if len(got) != 2 {
		t.Fatalf("intervals = %d, want 2", len(got))
	}
	if got[0].end == nil || *got[0].end != now.Unix() {
		t.Fatalf("online interval should end at last seen: %+v", got[0])
	}
	if got[1].online != 0 || got[1].start != now.Unix() {
		t.Fatalf("offline interval should start at last seen: %+v", got[1])
	}
}

func TestPersonStateFollowsDevices(t *testing.T) {
	s := openTest(t)
	now := time.Now().Add(-time.Hour).Truncate(time.Second)
	p, err := s.CreatePerson("Alice", "alice", "#fff")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertDevice(DeviceMeta{MAC: "aa:00:00:00:00:01", Name: "Phone"}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDeviceOwner("aa:00:00:00:00:01", &p.ID, "phone", false); err != nil {
		t.Fatal(err)
	}

	// No device state yet: the person is away.
	changed, home, err := s.UpdatePersonState(p.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if !changed || home {
		t.Fatalf("initial state changed=%v home=%v, want away", changed, home)
	}

	if _, err := s.UpdateDeviceState("aa:00:00:00:00:01", true, now, 0); err != nil {
		t.Fatal(err)
	}
	changed, home, err = s.UpdatePersonState(p.ID, now)
	if err != nil || !changed || !home {
		t.Fatalf("after online: changed=%v home=%v err=%v", changed, home, err)
	}

	// Being offline (grace 0) flips the person back to away.
	if _, err := s.UpdateDeviceState("aa:00:00:00:00:01", false, now.Add(time.Hour), 0); err != nil {
		t.Fatal(err)
	}
	changed, home, err = s.UpdatePersonState(p.ID, now.Add(time.Hour))
	if err != nil || !changed || home {
		t.Fatalf("after offline: changed=%v home=%v err=%v", changed, home, err)
	}

	ivs, err := s.PersonIntervals(p.ID, now.Add(-2*time.Hour), now.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(ivs) != 3 {
		t.Fatalf("intervals = %d, want 3", len(ivs))
	}
	if ivs[1].State != true || ivs[2].State != false {
		t.Fatalf("unexpected states: %+v", ivs)
	}
}

func TestIgnoredDeviceDoesNotCount(t *testing.T) {
	s := openTest(t)
	now := time.Now().Add(-time.Hour).Truncate(time.Second)
	p, _ := s.CreatePerson("Bob", "bob", "#fff")
	if err := s.UpsertDevice(DeviceMeta{MAC: "aa:00:00:00:00:02", Name: "Laptop"}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDeviceOwner("aa:00:00:00:00:02", &p.ID, "laptop", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateDeviceState("aa:00:00:00:00:02", true, now, 0); err != nil {
		t.Fatal(err)
	}
	_, home, err := s.UpdatePersonState(p.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if home {
		t.Fatal("an ignored device must not make the person home")
	}
}

func TestOnlyPhonesCountForPresence(t *testing.T) {
	s := openTest(t)
	now := time.Now().Add(-time.Hour).Truncate(time.Second)
	p, err := s.CreatePerson("Sam", "sam", "#fff")
	if err != nil {
		t.Fatal(err)
	}

	// A laptop with presence ticked and online must not create a person state.
	if err := s.UpsertDevice(DeviceMeta{MAC: "aa:00:00:00:00:20", Name: "Mac"}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDeviceOwner("aa:00:00:00:00:20", &p.ID, "laptop", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateDeviceState("aa:00:00:00:00:20", true, now, 0); err != nil {
		t.Fatal(err)
	}
	changed, home, err := s.UpdatePersonState(p.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if changed || home {
		t.Fatalf("laptop must not decide presence: changed=%v home=%v", changed, home)
	}
	if ivs, _ := s.PersonIntervals(p.ID, now.Add(-time.Hour), now.Add(time.Hour)); len(ivs) != 0 {
		t.Fatalf("laptop created person intervals: %+v", ivs)
	}

	// A phone that is offline makes the person away, even with the laptop online.
	phone := "aa:00:00:00:00:21"
	if err := s.UpsertDevice(DeviceMeta{MAC: phone, Name: "Phone"}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDeviceOwner(phone, &p.ID, "phone", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateDeviceState(phone, false, now, 0); err != nil {
		t.Fatal(err)
	}
	changed, home, err = s.UpdatePersonState(p.ID, now)
	if err != nil || !changed || home {
		t.Fatalf("phone offline should be away: changed=%v home=%v err=%v", changed, home, err)
	}

	// The phone coming online makes the person home.
	if _, err := s.UpdateDeviceState(phone, true, now, 0); err != nil {
		t.Fatal(err)
	}
	changed, home, err = s.UpdatePersonState(p.ID, now)
	if err != nil || !changed || !home {
		t.Fatalf("phone online should be home: changed=%v home=%v err=%v", changed, home, err)
	}

	// Turning presence off for the phone leaves no presence device: unknown,
	// and the open interval is closed.
	if err := s.SetDeviceOwner(phone, &p.ID, "phone", true); err != nil {
		t.Fatal(err)
	}
	changed, home, err = s.UpdatePersonState(p.ID, now)
	if err != nil || changed || home {
		t.Fatalf("no presence phone should be unknown: changed=%v home=%v err=%v", changed, home, err)
	}
	ivs, err := s.PersonIntervals(p.ID, now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(ivs) == 0 || ivs[len(ivs)-1].End.IsZero() {
		t.Fatalf("open interval should be closed, got %+v", ivs)
	}
}

func TestUnseenDevicesArePrunedAtStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Hour).Truncate(time.Second)

	if err := s.UpsertDevice(DeviceMeta{MAC: "aa:00:00:00:00:30", Name: "Ghost"}, now); err != nil {
		t.Fatal(err)
	}
	p, err := s.CreatePerson("Sam", "sam", "#fff")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertDevice(DeviceMeta{MAC: "aa:00:00:00:00:31", Name: "Assigned"}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDeviceOwner("aa:00:00:00:00:31", &p.ID, "laptop", false); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertDevice(DeviceMeta{MAC: "aa:00:00:00:00:32", Name: "Seen"}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateDeviceState("aa:00:00:00:00:32", true, now, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	devs, err := s2.Devices()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, d := range devs {
		got[d.MAC] = true
	}
	if got["aa:00:00:00:00:30"] {
		t.Fatal("unseen unassigned device was not pruned")
	}
	if !got["aa:00:00:00:00:31"] {
		t.Fatal("assigned unseen device should be kept")
	}
	if !got["aa:00:00:00:00:32"] {
		t.Fatal("seen device should be kept")
	}
	if len(devs) != 2 {
		t.Fatalf("devices = %d, want 2: %+v", len(devs), devs)
	}
}

func TestEvents(t *testing.T) {
	s := openTest(t)
	now := time.Now().Truncate(time.Second)

	e := Event{
		EventKey: "late:1:100", Kind: "late", Title: "Jen is late",
		Body: "Expected 17:40", URL: "/person/2", Priority: "high", CreatedAt: now,
	}
	inserted, err := s.AddEvent(e)
	if err != nil || !inserted {
		t.Fatalf("insert: inserted=%v err=%v", inserted, err)
	}
	inserted, err = s.AddEvent(e)
	if err != nil || inserted {
		t.Fatalf("duplicate should be ignored: inserted=%v err=%v", inserted, err)
	}

	list, err := s.Events(EventQuery{Limit: 10})
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	if list[0].Title != "Jen is late" || list[0].ReadAt != nil {
		t.Fatalf("unexpected row: %+v", list[0])
	}
	count, err := s.EventUnreadCount()
	if err != nil || count != 1 {
		t.Fatalf("unread = %d err=%v", count, err)
	}
	if err := s.MarkEventRead(list[0].ID, now); err != nil {
		t.Fatal(err)
	}
	if count, _ = s.EventUnreadCount(); count != 0 {
		t.Fatalf("unread after read = %d", count)
	}
	if unread, _ := s.Events(EventQuery{Limit: 10, UnreadOnly: true}); len(unread) != 0 {
		t.Fatalf("unread list should be empty: %+v", unread)
	}

	if _, err := s.AddEvent(Event{EventKey: "new:aa", Kind: "new_device", Title: "New", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if count, _ = s.EventUnreadCount(); count != 1 {
		t.Fatalf("unread = %d, want 1", count)
	}
	if err := s.MarkAllEventsRead(now); err != nil {
		t.Fatal(err)
	}
	if count, _ = s.EventUnreadCount(); count != 0 {
		t.Fatalf("unread after read all = %d", count)
	}
}

func TestEventFilters(t *testing.T) {
	s := openTest(t)
	now := time.Now().Truncate(time.Second)
	person := int64(7)
	rows := []Event{
		{EventKey: "a", Kind: "arrived", PersonID: &person, Title: "A", CreatedAt: now.Add(-3 * time.Minute)},
		{EventKey: "b", Kind: "return_soon", PersonID: &person, Title: "B", CreatedAt: now.Add(-2 * time.Minute)},
		{EventKey: "c", Kind: "late", PersonID: &person, Title: "C", CreatedAt: now.Add(-time.Minute)},
		{EventKey: "d", Kind: "new_device", Title: "D", CreatedAt: now},
	}
	for _, e := range rows {
		if _, err := s.AddEvent(e); err != nil {
			t.Fatal(err)
		}
	}
	predictions, err := s.Events(EventQuery{Limit: 10, Kind: "prediction"})
	if err != nil || len(predictions) != 2 {
		t.Fatalf("predictions = %+v err=%v", predictions, err)
	}
	personEvents, err := s.Events(EventQuery{Limit: 10, PersonID: &person})
	if err != nil || len(personEvents) != 3 {
		t.Fatalf("person events = %+v err=%v", personEvents, err)
	}
	newest, err := s.Events(EventQuery{Limit: 2})
	if err != nil || len(newest) != 2 || newest[0].Kind != "new_device" {
		t.Fatalf("newest = %+v err=%v", newest, err)
	}
	older, err := s.Events(EventQuery{Limit: 10, BeforeID: newest[1].ID})
	if err != nil || len(older) != 2 {
		t.Fatalf("older = %+v err=%v", older, err)
	}
}

func TestPendingEvents(t *testing.T) {
	s := openTest(t)
	now := time.Now().Truncate(time.Second)

	add := func(key, kind string, early bool) int64 {
		ok, err := s.AddEvent(Event{
			EventKey: key, Kind: kind, Title: key, Body: "body",
			Priority: "default", Early: early, CreatedAt: now,
		})
		if err != nil || !ok {
			t.Fatalf("add %s: ok=%v err=%v", key, ok, err)
		}
		list, _ := s.Events(EventQuery{Limit: 10})
		return list[0].ID
	}

	normalID := add("normal", "late", false)
	add("early", "late", true)

	pending, err := s.PendingEvents(10, false)
	if err != nil || len(pending) != 1 || pending[0].ID != normalID {
		t.Fatalf("pending = %+v err=%v", pending, err)
	}
	withEarly, _ := s.PendingEvents(10, true)
	if len(withEarly) != 2 {
		t.Fatalf("pending with early = %+v", withEarly)
	}

	if err := s.MarkEventPushed(normalID, now); err != nil {
		t.Fatal(err)
	}
	pending, _ = s.PendingEvents(10, false)
	if len(pending) != 0 {
		t.Fatalf("normal row still pending: %+v", pending)
	}
	pending, _ = s.PendingEvents(10, true)
	if len(pending) != 1 || !pending[0].Early {
		t.Fatalf("early row should remain pending: %+v", pending)
	}
	if pending[0].PushedAt != nil {
		t.Fatalf("early row should not be marked pushed: %+v", pending[0])
	}
}

func TestDayMarkers(t *testing.T) {
	s := openTest(t)
	p, err := s.CreatePerson("Sam", "sam", "#fff")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.AddDayMarker(p.ID, "bogus", "2026-12-04", ""); err == nil {
		t.Fatal("invalid kind should fail")
	}
	if _, err := s.AddDayMarker(p.ID, DayMarkerOneOff, "not-a-date", ""); err == nil {
		t.Fatal("invalid date should fail")
	}

	oneOff, err := s.AddDayMarker(p.ID, DayMarkerOneOff, "2026-12-04", "sick day")
	if err != nil {
		t.Fatal(err)
	}
	if oneOff.Day != "2026-12-04" || oneOff.Note != "sick day" {
		t.Fatalf("unexpected marker: %+v", oneOff)
	}
	if _, err := s.AddDayMarker(p.ID, DayMarkerScheduled, "2026-12-11", "every other Friday"); err != nil {
		t.Fatal(err)
	}
	// Re-adding the same marker updates the note instead of duplicating it.
	again, err := s.AddDayMarker(p.ID, DayMarkerOneOff, "2026-12-04", "sick")
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != oneOff.ID || again.Note != "sick" {
		t.Fatalf("duplicate marker should update: %+v", again)
	}

	list, err := s.DayMarkers(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("markers = %d, want 2: %+v", len(list), list)
	}
	if list[0].Kind != DayMarkerOneOff || list[1].Kind != DayMarkerScheduled {
		t.Fatalf("unexpected marker order: %+v", list)
	}

	if err := s.DeleteDayMarker(p.ID, oneOff.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.DayMarkers(p.ID); len(list) != 1 {
		t.Fatalf("markers after delete = %d, want 1", len(list))
	}

	// Deleting the person removes the remaining marker through the foreign key.
	if err := s.DeletePerson(p.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.DayMarkers(p.ID); len(list) != 0 {
		t.Fatalf("markers after person delete = %d, want 0", len(list))
	}
}

func TestBackfillEvents(t *testing.T) {
	s := openTest(t)
	loc := time.UTC
	now := time.Now().Truncate(time.Second)

	p, err := s.CreatePerson("Sam", "sam", "#fff")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertPersonIntervals(p.ID, []Interval{
		{Start: now.Add(-3 * time.Hour), End: now.Add(-2 * time.Hour), State: true},
		{Start: now.Add(-2 * time.Hour), End: now.Add(-time.Hour), State: false},
		{Start: now.Add(-time.Hour), State: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.BackfillEvents(loc); err != nil {
		t.Fatal(err)
	}
	if err := s.BackfillEvents(loc); err != nil {
		t.Fatal(err)
	}
	list, err := s.Events(EventQuery{Limit: 10})
	if err != nil || len(list) != 3 {
		t.Fatalf("backfill events = %d %+v err=%v", len(list), list, err)
	}
	if list[0].Kind != "arrived" || list[1].Kind != "left" || list[2].Kind != "arrived" {
		t.Fatalf("unexpected kinds: %+v", list)
	}
	if pending, _ := s.PendingEvents(10, true); len(pending) != 0 {
		t.Fatalf("backfilled events should not be pushed: %+v", pending)
	}
	if unread, _ := s.EventUnreadCount(); unread != 0 {
		t.Fatalf("backfilled events should be read, got %d unread", unread)
	}
}
