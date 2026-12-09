package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
)

const (
	// RecordFile holds the pool record in the state folder (on a pool).
	RecordFile = "storage-history.json"
	// PointEvery is the spacing of the usage points; MaxPoints of them cover
	// 90 days.
	PointEvery = 6 * time.Hour
	MaxPoints  = 360
	// forget drops a pool from the record when it has not been seen for so long.
	forget = 90 * 24 * time.Hour
	// maxRecord bounds the file read back: 16 pools of 360 points is under 300 KB.
	maxRecord = 1 << 20
)

// point is [Unix seconds, bytes in use, total bytes].
type point [3]uint64

type poolRecord struct {
	Points []point `json:"points"`
	// Sync and Scrub are the last runs seen, kept because MOS's logs are in
	// RAM and gone after a restart.
	Sync  *Run `json:"sync,omitempty"`
	Scrub *Run `json:"scrub,omitempty"`
	// GoodSync is the last successful sync seen (Unix seconds).
	GoodSync int64 `json:"good_sync,omitempty"`
}

type record struct {
	Version int                    `json:"version"`
	Pools   map[string]*poolRecord `json:"pools"`
}

// load reads the record in dir. A missing file gives an empty record; a
// damaged one gives an empty record and an error, and is replaced at the
// next save.
func load(dir string) (*record, error) {
	empty := &record{Version: 1, Pools: map[string]*poolRecord{}}
	path := filepath.Join(dir, RecordFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return empty, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxRecord {
		return empty, fmt.Errorf("%s is not a small regular file", RecordFile)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return empty, err
	}
	var r record
	if err := json.Unmarshal(data, &r); err != nil {
		return empty, err
	}
	if r.Version != 1 {
		return empty, fmt.Errorf("%s has version %d", RecordFile, r.Version)
	}
	clean := &record{Version: 1, Pools: map[string]*poolRecord{}}
	for name, p := range r.Pools {
		if p == nil || !poolName.MatchString(name) || len(clean.Pools) >= MaxPools {
			continue
		}
		q := &poolRecord{Sync: cleanRun(p.Sync), Scrub: cleanRun(p.Scrub), GoodSync: max(p.GoodSync, 0)}
		var last uint64
		for _, pt := range p.Points {
			if pt[0] <= last || pt[2] == 0 || pt[1] > pt[2] {
				continue // out of order or impossible
			}
			last = pt[0]
			q.Points = append(q.Points, pt)
		}
		if len(q.Points) > MaxPoints {
			q.Points = q.Points[len(q.Points)-MaxPoints:]
		}
		clean.Pools[name] = q
	}
	return clean, nil
}

func cleanRun(r *Run) *Run {
	if r == nil || r.Time <= 0 || (r.Outcome != "ok" && r.Outcome != "error") {
		return nil
	}
	return &Run{Time: r.Time, Outcome: r.Outcome}
}

// pool returns the pool's record, creating it.
func (r *record) pool(name string) *poolRecord {
	p := r.Pools[name]
	if p == nil {
		p = &poolRecord{}
		r.Pools[name] = p
	}
	return p
}

// add records the pool's usage when the last point is PointEvery old, or the
// pool's size changed. It reports whether the record changed.
func (r *record) add(p metrics.Pool, now time.Time) bool {
	if p.Total == 0 {
		return false
	}
	if r.Pools[p.Name] == nil && len(r.Pools) >= MaxPools {
		return false
	}
	q := r.pool(p.Name)
	t := uint64(now.Unix())
	pt := point{t, p.Used(), p.Total}
	if n := len(q.Points); n > 0 {
		last := q.Points[n-1]
		if t <= last[0] {
			return false // the clock went back: wait for it
		}
		if last[2] == p.Total && now.Sub(time.Unix(int64(last[0]), 0)) < PointEvery {
			return false
		}
	}
	q.Points = append(q.Points, pt)
	if len(q.Points) > MaxPoints {
		q.Points = append([]point{}, q.Points[len(q.Points)-MaxPoints:]...)
	}
	return true
}

// seen keeps the runs the logs show, when they are newer than the record's.
func (r *record) seen(pool string, now saw) bool {
	q := r.Pools[pool]
	if q == nil {
		if len(r.Pools) >= MaxPools || (now.Sync == nil && now.Scrub == nil && now.GoodSync == 0) {
			return false
		}
		q = r.pool(pool)
	}
	changed := false
	if l := later(now.Sync, q.Sync); l != q.Sync {
		q.Sync, changed = l, true
	}
	if l := later(now.Scrub, q.Scrub); l != q.Scrub {
		q.Scrub, changed = l, true
	}
	if now.GoodSync > q.GoodSync {
		q.GoodSync, changed = now.GoodSync, true
	}
	return changed
}

// save drops pools not seen for a long time and writes the record through
// a temporary file.
func (r *record) save(dir string, now time.Time) error {
	for name, q := range r.Pools {
		lastSeen := int64(0)
		if n := len(q.Points); n > 0 {
			lastSeen = int64(q.Points[n-1][0])
		}
		for _, run := range []*Run{q.Sync, q.Scrub} {
			if run != nil && run.Time > lastSeen {
				lastSeen = run.Time
			}
		}
		lastSeen = max(lastSeen, q.GoodSync)
		if now.Sub(time.Unix(lastSeen, 0)) > forget {
			delete(r.Pools, name)
		}
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".storage-history-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, RecordFile))
}
