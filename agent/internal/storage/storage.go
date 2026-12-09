// Package storage reports what MOS already knows about this server's disks
// and parity, and keeps a small record of pool usage for a pool-full
// forecast (docs/FUTURE-FEATURES.md F-06, DECISIONS D-063).
//
// It never runs smartctl or snapraid and never opens a disk device. Disk
// health comes from the state files of the smartd that MOS configures and
// starts (with "-n standby", so smartd itself never wakes a sleeping disk);
// parity from the files MOS's mos-snapraid script leaves; pool usage from the
// sampler, which already calls statfs on mounted pools. Disk serial numbers
// are read from smartd's file names only to find the kernel name of the disk,
// and are never kept, logged or sent.
package storage

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
)

const (
	// Every is how often the files are read. Disk health and parity change
	// slowly; reading files costs nothing on the disks.
	Every = 30 * time.Minute
	// MaxDisks and MaxPools bound every answer, own or received.
	MaxDisks = 64
	MaxPools = 16
)

// Disk is one disk as MOS's smartd last saw it. Every count is left out when
// smartd's state does not hold it (an NVMe disk, a disk smartd cannot read).
type Disk struct {
	// Name is the kernel name (sda, nvme0n1), "" when it could not be found.
	Name  string `json:"name"`
	Model string `json:"model,omitempty"`
	// Type is smartd's word for the interface: ata, nvme or scsi.
	Type          string  `json:"type,omitempty"`
	TempC         *int    `json:"temp_c,omitempty"`
	Reallocated   *uint64 `json:"reallocated,omitempty"`   // attribute 5
	Pending       *uint64 `json:"pending,omitempty"`       // attribute 197
	Uncorrectable *uint64 `json:"uncorrectable,omitempty"` // attribute 198
	Reported      *uint64 `json:"reported,omitempty"`      // attribute 187
	CRCErrors     *uint64 `json:"crc_errors,omitempty"`    // attribute 199
	PowerOnHours  *uint64 `json:"power_on_hours,omitempty"`
	ErrorLog      *uint64 `json:"error_log,omitempty"` // ATA error log count
	// Updated is when smartd last wrote its state for this disk (Unix
	// seconds): smartd skips a sleeping disk, so an old time is normal for
	// a disk that sleeps.
	Updated int64 `json:"updated,omitempty"`
	// Attention is true when a sector count that should stay at zero is
	// not zero (reallocated, pending, uncorrectable, reported).
	Attention bool `json:"attention"`
}

// Run is the last SnapRAID sync or scrub this server has seen finish.
type Run struct {
	Time int64 `json:"time"`
	// Outcome is "ok" or "error".
	Outcome string `json:"outcome"`
}

// Check is the last result of a SnapRAID check, as MOS recorded it.
type Check struct {
	// Time is as MOS wrote it ("2026-12-08 03:00:00", the server's local time).
	Time          string `json:"time,omitempty"`
	Status        string `json:"status,omitempty"`
	Errors        *int   `json:"errors,omitempty"`
	Unrecoverable *int   `json:"unrecoverable,omitempty"`
}

// Parity is a pool's SnapRAID state.
type Parity struct {
	// Running: a SnapRAID operation is under way on this pool now.
	Running bool `json:"running"`
	Sync    *Run `json:"sync,omitempty"`
	Scrub   *Run `json:"scrub,omitempty"`
	// GoodSync is when the last successful sync finished (Unix seconds),
	// left out when none is known; the last sync may have failed since.
	GoodSync int64 `json:"good_sync,omitempty"`
	// Check is MOS's record of the last check, when there is one.
	Check *Check `json:"check,omitempty"`
}

// Forecast says when a pool will be full at its recent rate.
type Forecast struct {
	// State: "rising" (Days is set), "steady" (not filling, or not within a
	// year), "learning" (fewer than MinSpan of points), "unknown" (no record:
	// no pool selected for the plugin's state).
	State string `json:"state"`
	Days  *int   `json:"days,omitempty"`
	// Points is how many points the line was drawn through; Since is the
	// first of them (Unix seconds).
	Points int   `json:"points"`
	Since  int64 `json:"since,omitempty"`
}

// Pool is one pool's part of the answer.
type Pool struct {
	Name     string   `json:"name"`
	Parity   *Parity  `json:"parity,omitempty"`
	Forecast Forecast `json:"forecast"`
}

// Answer is this server's storage report.
type Answer struct {
	// ObservedAt is when the files were last read; 0: not read yet.
	ObservedAt int64 `json:"observed_at"`
	// SMART is "smartd" when MOS's smartd state was found, "none" otherwise.
	SMART string `json:"smart"`
	Disks []Disk `json:"disks"`
	Pools []Pool `json:"pools"`
	// History says whether the pool record is kept ("pool": on the selected
	// pool) or not ("none": no pool, so no forecast).
	History string `json:"history"`
}

// Options are what the collector reads from.
type Options struct {
	// Root replaces "/" so tests can read a fixture tree.
	Root string
	// Pools returns the pools the sampler sees now, and whether they have
	// not been read yet after a start.
	Pools func() ([]metrics.Pool, bool)
	// StateDir is the folder for the pool record; Writable says whether it
	// is on a mounted pool now. The record is never written otherwise.
	StateDir func() string
	Writable func() bool
	Now      func() time.Time
	// Warn reports a problem with the record (a damaged file, a failed write).
	Warn func(msg string, err error)
}

// Collector reads and remembers. Create it with New and start it with Run.
type Collector struct {
	opts Options

	mu     sync.Mutex
	answer Answer
	rec    *record
	loaded string // state folder the record was loaded from
}

// New returns a collector that has read nothing yet.
func New(opts Options) *Collector {
	if opts.Root == "" {
		opts.Root = "/"
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Warn == nil {
		opts.Warn = func(string, error) {}
	}
	return &Collector{opts: opts, answer: Answer{SMART: "none", Disks: []Disk{}, Pools: []Pool{}, History: "none"}}
}

// Run reads once shortly after start and then every Every.
func (c *Collector) Run(ctx context.Context) {
	first := time.NewTimer(30 * time.Second)
	defer first.Stop()
	select {
	case <-ctx.Done():
		return
	case <-first.C:
	}
	c.Collect()
	t := time.NewTicker(Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.Collect()
		}
	}
}

// Answer returns the latest report.
func (c *Collector) Answer() Answer {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.answer
	out.Disks = append([]Disk{}, c.answer.Disks...)
	out.Pools = append([]Pool{}, c.answer.Pools...)
	return out
}

// Collect reads every source once and updates the report and the record.
func (c *Collector) Collect() {
	now := c.opts.Now()
	disks, found := readSMART(c.opts.Root)
	var pools []metrics.Pool
	pending := true
	if c.opts.Pools != nil {
		pools, pending = c.opts.Pools()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	rec := c.record()
	changed := false
	out := Answer{ObservedAt: now.Unix(), SMART: "none", Disks: disks, Pools: []Pool{}, History: "none"}
	if found {
		out.SMART = "smartd"
	}
	if rec != nil {
		out.History = "pool"
	}
	names := map[string]bool{}
	for _, p := range pools {
		if !poolName.MatchString(p.Name) || names[p.Name] || len(out.Pools) >= MaxPools {
			continue
		}
		names[p.Name] = true
		row := Pool{Name: p.Name, Forecast: Forecast{State: "unknown"}}
		if rec != nil {
			if !pending && rec.add(p, now) {
				changed = true
			}
			row.Forecast = forecast(rec.Pools[p.Name], p.Available, now)
		}
		if parity, saw := readParity(c.opts.Root, p.Name); parity != nil {
			if rec != nil {
				if rec.seen(p.Name, saw) {
					changed = true
				}
				if known := rec.Pools[p.Name]; known != nil {
					parity.Sync, parity.Scrub = later(parity.Sync, known.Sync), later(parity.Scrub, known.Scrub)
					parity.GoodSync = max(parity.GoodSync, known.GoodSync)
				}
			}
			row.Parity = parity
		}
		out.Pools = append(out.Pools, row)
	}
	sort.Slice(out.Pools, func(i, j int) bool { return out.Pools[i].Name < out.Pools[j].Name })
	if rec != nil && changed {
		if err := rec.save(c.loaded, now); err != nil {
			c.opts.Warn("the storage record could not be saved", err)
		}
	}
	c.answer = out
}

// record loads the pool record when the state folder is on a mounted pool,
// and forgets it when it is not.
func (c *Collector) record() *record {
	dir := ""
	if c.opts.StateDir != nil {
		dir = c.opts.StateDir()
	}
	if dir == "" || c.opts.Writable == nil || !c.opts.Writable() {
		c.rec, c.loaded = nil, ""
		return nil
	}
	if c.rec == nil || c.loaded != dir {
		rec, err := load(dir)
		if err != nil {
			c.opts.Warn("the storage record was damaged and has been started again", err)
		}
		c.rec, c.loaded = rec, dir
	}
	return c.rec
}

func later(a, b *Run) *Run {
	switch {
	case a == nil:
		return b
	case b == nil || a.Time >= b.Time:
		return a
	}
	return b
}
