// Package collector polls the router and maintains presence state.
package collector

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"home-presence/internal/router"
	"home-presence/internal/store"
)

// Source is anything that can produce a router snapshot.
type Source interface {
	Snapshot(ctx context.Context) (*router.Snapshot, error)
}

// Hooks receive collector events.
type Hooks struct {
	OnPoll         func()
	OnPersonChange func(personID int64, home bool, at time.Time)
	OnNewDevice    func(mac string)
}

// Collector polls a Source on an interval.
type Collector struct {
	src      Source
	st       *store.Store
	interval time.Duration
	grace    time.Duration
	log      *slog.Logger
	hooks    Hooks

	mu        sync.Mutex
	failures  int
	lastErr   string
	lastOK    time.Time
	firstPoll bool
}

// New builds a collector.
func New(src Source, st *store.Store, interval, grace time.Duration, log *slog.Logger) *Collector {
	return &Collector{src: src, st: st, interval: interval, grace: grace, log: log, firstPoll: true}
}

// SetHooks installs callbacks.
func (c *Collector) SetHooks(h Hooks) { c.hooks = h }

// Run polls until the context is cancelled.
func (c *Collector) Run(ctx context.Context) {
	delay := time.Duration(0)
	for {
		if delay > 0 {
			t := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
		start := time.Now()
		err := c.Poll(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.mu.Lock()
			c.failures++
			c.lastErr = err.Error()
			f := c.failures
			c.mu.Unlock()
			delay = c.interval * time.Duration(1<<min(f, 4))
			if delay > 5*time.Minute {
				delay = 5 * time.Minute
			}
			c.log.Warn("poll failed", "err", err, "retry_in", delay.Round(time.Second))
		} else {
			c.mu.Lock()
			c.failures = 0
			c.lastErr = ""
			c.lastOK = time.Now()
			c.mu.Unlock()
			delay = c.interval - time.Since(start)
			if delay < time.Second {
				delay = time.Second
			}
		}
	}
}

// Status reports the last poll outcome.
type Status struct {
	LastOK   time.Time
	LastErr  string
	Failures int
}

// Status returns a copy of the collector health.
func (c *Collector) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Status{LastOK: c.lastOK, LastErr: c.lastErr, Failures: c.failures}
}

// Poll performs one router poll and applies the state changes.
func (c *Collector) Poll(ctx context.Context) error {
	snap, err := c.src.Snapshot(ctx)
	if err != nil {
		now := time.Now()
		_ = c.st.LogPoll(now, false, 0, 0, err.Error())
		return err
	}
	now := snap.TakenAt
	if now.IsZero() {
		now = time.Now()
	}

	known := make(map[string]router.Device, len(snap.Devices))
	for _, d := range snap.Devices {
		known[d.MAC] = d
	}
	for mac := range snap.Stations {
		if _, ok := known[mac]; !ok {
			known[mac] = router.Device{MAC: mac}
		}
	}

	for mac, d := range known {
		station, hasStation := snap.Stations[mac]
		online := hasStation && station.Online
		exists, err := c.st.DeviceExists(mac)
		if err != nil {
			return fmt.Errorf("exists %s: %w", mac, err)
		}
		if !online && !exists {
			// The router knows this device, but this service has never seen
			// it online. Keep it out of the list until it connects.
			continue
		}
		ip := d.IP
		if ip == "" && hasStation {
			ip = station.IP
		}
		meta := store.DeviceMeta{
			MAC: d.MAC, IP: ip, Hostname: d.Hostname, Name: d.Name,
			Vendor: d.Vendor, UIType: d.UIType, UIModel: d.UIModel,
			FirstSeen: d.FirstSeen, LastActive: d.LastActive,
		}
		if hasStation {
			meta.Band = station.Band
			meta.Signal = station.Signal
			meta.LinkRate = station.LinkRate
		}
		if err := c.st.UpsertDevice(meta, now); err != nil {
			return fmt.Errorf("upsert %s: %w", mac, err)
		}
		if _, err := c.st.UpdateDeviceState(mac, online, now, c.grace); err != nil {
			return fmt.Errorf("state %s: %w", mac, err)
		}
		if online && !exists && !c.firstPoll && c.hooks.OnNewDevice != nil {
			c.hooks.OnNewDevice(mac)
		}
	}

	people, err := c.st.People()
	if err != nil {
		return err
	}
	for _, p := range people {
		changed, home, err := c.st.UpdatePersonState(p.ID, now)
		if err != nil {
			return fmt.Errorf("person %d: %w", p.ID, err)
		}
		if changed && c.hooks.OnPersonChange != nil {
			c.hooks.OnPersonChange(p.ID, home, now)
		}
	}

	_ = c.st.LogPoll(now, true, len(known), len(snap.Stations), "")
	c.firstPoll = false
	if c.hooks.OnPoll != nil {
		c.hooks.OnPoll()
	}
	return nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
