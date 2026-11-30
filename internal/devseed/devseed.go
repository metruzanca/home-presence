// Package devseed generates a believable demo household so the dashboard and
// the routine engine can be exercised without a router. It is only used when
// DEV_MOCK/DEV_SEED are set.
package devseed

import (
	"context"
	"fmt"
	"time"

	"home-presence/internal/router"
	"home-presence/internal/store"
)

// PersonSpec describes one demo person and their devices.
type PersonSpec struct {
	Name       string
	Slug       string
	Color      string
	PhoneMAC   string
	PhoneName  string
	LaptopMAC  string
	LaptopName string
	Leave      float64 // usual workday departure, minutes after midnight
	Return     float64 // usual workday return
}

// People is the demo household.
var People = []PersonSpec{
	{Name: "Alice", Slug: "alice", Color: "#5b8def", PhoneMAC: "aa:00:00:00:00:01", PhoneName: "Alice iPhone",
		LaptopMAC: "aa:00:00:00:00:03", LaptopName: "Alice MacBook", Leave: 485, Return: 1060},
	{Name: "Bob", Slug: "bob", Color: "#3fb950", PhoneMAC: "aa:00:00:00:00:02", PhoneName: "Bob Pixel",
		LaptopMAC: "aa:00:00:00:00:04", LaptopName: "Bob ThinkPad", Leave: 452, Return: 1095},
}

// Span is one away window on a day, in minutes after local midnight.
type Span struct {
	Leave  float64
	Return float64
}

type rng struct{ s uint64 }

func newRNG(seed uint64) *rng { return &rng{s: seed + 0x9e3779b97f4a7c15} }

func (r *rng) next() uint64 {
	r.s += 0x9e3779b97f4a7c15
	z := r.s
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (r *rng) float() float64 { return float64(r.next()>>11) / float64(1<<53) }

func (r *rng) intn(n int) int { return int(r.next() % uint64(n)) }

func (r *rng) chance(p float64) bool { return r.float() < p }

func jitter(r *rng, minutes float64) float64 { return (r.float()*2 - 1) * minutes }

// Away returns the away spans for one person on one local day.
func Away(name string, date time.Time) []Span {
	spec := specFor(name)
	if spec == nil {
		return nil
	}
	seed := fnv64(spec.Slug + date.Format("2006-01-02"))
	r := newRNG(seed)

	switch date.Weekday() {
	case time.Saturday:
		var spans []Span
		start := 10*60 + 15 + jitter(r, 25)
		spans = append(spans, Span{Leave: start, Return: start + 130 + jitter(r, 25)})
		if r.chance(0.3) {
			s2 := 15*60 + 10 + jitter(r, 40)
			spans = append(spans, Span{Leave: s2, Return: s2 + 80 + jitter(r, 20)})
		}
		return spans
	case time.Sunday:
		return nil
	}

	// A weekday. Roughly one day in eight is a day off.
	if r.chance(0.12) {
		return nil
	}
	leave := spec.Leave + jitter(r, 9)
	ret := spec.Return + jitter(r, 12)
	if date.Weekday() == time.Friday {
		leave += 10
		ret -= 65
	}
	if r.chance(0.10) {
		ret += 50 + r.float()*70 // the occasional late day
	}
	if date.Weekday() == time.Wednesday && r.chance(0.55) {
		gymLeave := 18*60 + 45 + jitter(r, 15)
		return []Span{
			{Leave: leave, Return: ret},
			{Leave: gymLeave, Return: gymLeave + 85 + jitter(r, 10)},
		}
	}
	return []Span{{Leave: leave, Return: ret}}
}

func specFor(name string) *PersonSpec {
	for i := range People {
		if People[i].Name == name || People[i].Slug == name {
			return &People[i]
		}
	}
	return nil
}

func fnv64(s string) uint64 {
	var h uint64 = 14695981039346656037
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

// Ensure creates the demo people, devices and eight weeks of history if the
// database is empty.
func Ensure(st *store.Store, loc *time.Location, now time.Time) error {
	existing, err := st.People()
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		return nil
	}

	personIDs := map[string]int64{}
	for _, p := range People {
		created, err := st.CreatePerson(p.Name, p.Slug, p.Color)
		if err != nil {
			return err
		}
		personIDs[p.Slug] = created.ID
	}

	type devSpec struct {
		mac, name, kind string
		person          *int64
		ignored         bool
		vendor          string
	}
	alice := personIDs["alice"]
	bob := personIDs["bob"]
	devices := []devSpec{
		{People[0].PhoneMAC, People[0].PhoneName, "phone", &alice, false, "Apple"},
		{People[1].PhoneMAC, People[1].PhoneName, "phone", &bob, false, "Google"},
		{People[0].LaptopMAC, People[0].LaptopName, "laptop", &alice, true, "Apple"},
		{People[1].LaptopMAC, People[1].LaptopName, "laptop", &bob, true, "Lenovo"},
		{"aa:00:00:00:00:10", "Living Room TV", "infra", nil, true, "Samsung"},
		{"aa:00:00:00:00:11", "raspberrypi", "infra", nil, true, "Raspberry Pi"},
		{"aa:00:00:00:00:12", "iPad", "tablet", nil, false, "Apple"},
	}
	for _, d := range devices {
		meta := store.DeviceMeta{
			MAC: d.mac, Name: d.name, Hostname: d.name, Vendor: d.vendor,
			UIType: d.kind, FirstSeen: now.AddDate(0, 0, -60),
		}
		if err := st.UpsertDevice(meta, now); err != nil {
			return err
		}
		// The demo household is synthetic history, so treat its devices as
		// already seen even if they are offline in the current snapshot.
		if err := st.MarkDeviceSeen(d.mac, now); err != nil {
			return err
		}
		if err := st.SetDeviceOwner(d.mac, d.person, d.kind, d.ignored); err != nil {
			return err
		}
	}

	from := midnight(now.In(loc), loc).AddDate(0, 0, -56)
	for _, p := range People {
		pid := personIDs[p.Slug]
		var personIVs, deviceIVs []store.Interval
		for d := from; d.Before(now); d = d.AddDate(0, 0, 1) {
			spans := Away(p.Name, d)
			ivs := dayIntervals(d, spans, now)
			personIVs = append(personIVs, ivs...)
			deviceIVs = append(deviceIVs, ivs...)
		}
		if err := st.InsertPersonIntervals(pid, personIVs); err != nil {
			return fmt.Errorf("seed person %s: %w", p.Name, err)
		}
		if err := st.InsertDeviceIntervals(p.PhoneMAC, deviceIVs); err != nil {
			return fmt.Errorf("seed device %s: %w", p.PhoneMAC, err)
		}
	}
	return nil
}

// dayIntervals turns away spans into alternating home/away intervals clipped
// to now. The final interval stays open so the collector can continue it.
func dayIntervals(day time.Time, spans []Span, now time.Time) []store.Interval {
	dayEnd := day.AddDate(0, 0, 1)
	if dayEnd.After(now) {
		dayEnd = now
	}
	if !dayEnd.After(day) {
		return nil
	}
	var out []store.Interval
	cursor := day
	appendIV := func(start, end time.Time, home bool) {
		if !end.After(start) {
			return
		}
		iv := store.Interval{Start: start, State: home}
		if end.Before(now) {
			iv.End = end
		}
		out = append(out, iv)
	}
	for _, s := range spans {
		start := day.Add(minutesDuration(s.Leave))
		end := day.Add(minutesDuration(s.Return))
		if start.Before(cursor) {
			start = cursor
		}
		if start.After(dayEnd) {
			break
		}
		if end.After(dayEnd) {
			end = dayEnd
		}
		appendIV(cursor, start, true)
		appendIV(start, end, false)
		cursor = end
		if !cursor.Before(dayEnd) {
			return out
		}
	}
	appendIV(cursor, dayEnd, true)
	return out
}

func minutesDuration(m float64) time.Duration {
	return time.Duration(m * float64(time.Minute))
}

func midnight(t time.Time, loc *time.Location) time.Time {
	l := t.In(loc)
	return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, loc)
}

// Mock implements collector.Source with the demo schedule.
type Mock struct {
	Loc *time.Location
}

// NewMock builds a mock source.
func NewMock(loc *time.Location) *Mock { return &Mock{Loc: loc} }

// Snapshot returns a synthetic router snapshot matching the demo schedule.
func (m *Mock) Snapshot(ctx context.Context) (*router.Snapshot, error) {
	now := time.Now().In(m.Loc)
	snap := &router.Snapshot{TakenAt: time.Now(), Stations: map[string]router.Station{}}

	add := func(mac, name, kind, vendor string, online bool, signal int) {
		band := "Ether"
		if kind == "phone" || kind == "tablet" {
			band = "5G"
		}
		snap.Devices = append(snap.Devices, router.Device{
			MAC: mac, IP: "192.168.1.200", Hostname: name, Name: name,
			Vendor: vendor, UIType: kind,
			FirstSeen: now.AddDate(0, 0, -60), LastActive: now,
		})
		snap.Stations[mac] = router.Station{
			MAC: mac, Online: online, Band: band, Signal: signal, SNR: 40, LinkRate: 866,
			LastConnect: now.Add(-2 * time.Hour),
		}
	}

	for _, p := range People {
		online := isHome(p.Name, now, m.Loc)
		sig := -48 - int(fnv64(p.Slug)%15)
		add(p.PhoneMAC, p.PhoneName, "phone", "Apple", online, sig)
		add(p.LaptopMAC, p.LaptopName, "laptop", "Apple", true, -60)
	}
	add("aa:00:00:00:00:10", "Living Room TV", "infra", "Samsung", true, -70)
	add("aa:00:00:00:00:11", "raspberrypi", "infra", "Raspberry Pi", true, 0)
	add("aa:00:00:00:00:12", "iPad", "tablet", "Apple", false, 0)
	// A device nobody has claimed, to exercise the enrollment flow.
	add("de:ad:be:ef:00:01", "Unknown phone", "", "", true, -66)
	return snap, nil
}

func isHome(name string, now time.Time, loc *time.Location) bool {
	day := midnight(now, loc)
	min := now.Sub(day).Minutes()
	for _, s := range Away(name, day) {
		if min >= s.Leave && min < s.Return {
			return false
		}
	}
	return true
}
