package metrics

// Pool figures an administrator can compare with MOS and `df` (D-038): the
// space a filesystem keeps back for root is counted on neither side of the
// percentage. And the "not read yet" state just after the agent started.

import (
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMountInfoPreservesNonbreakingSpaces(t *testing.T) {
	const target = "/mnt/other\u00a0pool"
	raw := "10 2 8:7 /sub\u00a0/incorrect " + target + " rw - ext4 example rw"
	if point, kind := mountLine(raw); point != target || kind != "ext4" {
		t.Fatal("path bytes changed the mount column")
	}
}

func TestPoolUsedPercentLeavesTheReserveOut(t *testing.T) {
	const gib = 1 << 30
	cases := []struct {
		what    string
		pool    Pool
		used    uint64
		percent float64
		ok      bool
	}{
		// The case seen in the lab: 2 % in use, 5 % kept back. It used to read 7 %.
		{"ext4 with 5 % reserve, 2 % in use", Pool{Total: 1000 * gib, Available: 930 * gib, Reserved: 50 * gib}, 20 * gib, 100 * 20.0 / 950, true},
		{"an empty pool with a reserve is at 0 %", Pool{Total: 1000 * gib, Available: 950 * gib, Reserved: 50 * gib}, 0, 0, true},
		{"nothing available is 100 %, reserve or not", Pool{Total: 1000 * gib, Available: 0, Reserved: 50 * gib}, 950 * gib, 100, true},
		{"no reserve: the figure every release gave", Pool{Total: 1000 * gib, Available: 250 * gib}, 750 * gib, 75, true},
		{"a pool that is all reserve", Pool{Total: 100, Available: 0, Reserved: 100}, 0, 100, true},
		{"no size", Pool{}, 0, 0, false},
		{"more available than there is", Pool{Total: 100, Available: 101}, 0, 0, false},
		{"reserve and available past the size", Pool{Total: 100, Available: 60, Reserved: 60}, 0, 0, false},
		{"sum overflows", Pool{Total: 100, Available: math.MaxUint64, Reserved: 2}, 0, 0, false},
	}
	for _, c := range cases {
		percent, ok := c.pool.UsedPercent()
		if ok != c.ok || math.Abs(percent-c.percent) > 1e-9 {
			t.Errorf("%s: %.4f %v, want %.4f %v", c.what, percent, ok, c.percent, c.ok)
		}
		if got := c.pool.Used(); got != c.used {
			t.Errorf("%s: used %d, want %d", c.what, got, c.used)
		}
	}
}

// begin takes the first sample, so Current has something to return.
func (h *host) begin(s *Sampler) {
	s.Refresh()
	s.r.prime()
	h.step(s)
}

func TestPoolsCarryTheReserve(t *testing.T) {
	h := newHost(t)
	h.write("proc/self/mountinfo", strings.Join([]string{
		"40 30 8:17 / /mnt/tank rw - ext4 /dev/sdb1 rw",
		"41 30 8:33 / /mnt/fast rw - xfs /dev/sdc1 rw",
		"42 30 8:49 / /mnt/odd rw - ext4 /dev/sdd1 rw",
		"43 30 8:65 / /mnt/unread rw - ext4 /dev/sde1 rw",
	}, "\n")+"\n")
	s := h.sampler(Options{
		Statfs: func(string) (uint64, uint64, error) { return 1000, 930, nil },
		Reserved: func(path string) (uint64, error) {
			switch filepath.Base(path) {
			case "tank":
				return 50, nil
			case "odd":
				return 500, nil // more than the size leaves room for: not believed
			case "unread":
				return 0, errors.New("no answer")
			}
			return 0, nil
		},
	})
	h.begin(s)
	got := map[string]uint64{}
	for _, p := range s.Current().Pools {
		got[p.Name] = p.Reserved
		if p.Total != 1000 || p.Available != 930 {
			t.Fatalf("%+v", p)
		}
	}
	if len(got) != 4 || got["tank"] != 50 || got["fast"] != 0 || got["odd"] != 0 || got["unread"] != 0 {
		t.Fatalf("reserved per pool: %v", got)
	}
	// The field is left out when zero, so the answer for a pool without a
	// reserve is byte for byte what 0.9.15 sent.
	raw, err := json.Marshal(Pool{Name: "fast", Total: 1000, Available: 930})
	if err != nil || string(raw) != `{"name":"fast","total_bytes":1000,"available_bytes":930}` {
		t.Fatalf("%s %v", raw, err)
	}
	raw, _ = json.Marshal(Pool{Name: "tank", Total: 1000, Available: 930, Reserved: 50})
	if string(raw) != `{"name":"tank","total_bytes":1000,"available_bytes":930,"reserved_bytes":50}` {
		t.Fatalf("%s", raw)
	}
}

// With Statfs replaced and Reserved not, as every earlier test does, pools
// have no reserve: those tests see the figures they always saw.
func TestNoReserveWithoutAReader(t *testing.T) {
	h := newHost(t)
	h.write("proc/self/mountinfo", "40 30 8:17 / /mnt/tank rw - ext4 /dev/sdb1 rw\n")
	s := h.sampler(Options{})
	h.begin(s)
	pools := s.Current().Pools
	if len(pools) != 1 || pools[0].Reserved != 0 {
		t.Fatalf("%+v", pools)
	}
}

func TestExportNamesTheReserveOnlyWhereThereIsOne(t *testing.T) {
	export := func(reserved uint64) string {
		h := newHost(t)
		h.write("proc/self/mountinfo", "40 30 8:17 / /mnt/tank rw - ext4 /dev/sdb1 rw\n41 30 8:33 / /mnt/fast rw - xfs /dev/sdc1 rw\n")
		s := h.sampler(Options{
			Statfs: func(string) (uint64, uint64, error) { return 1000, 930, nil },
			Reserved: func(path string) (uint64, error) {
				if filepath.Base(path) == "tank" {
					return reserved, nil
				}
				return 0, nil
			},
		})
		h.begin(s)
		return string(s.Export(ExportInfo{}))
	}
	if plain := export(0); strings.Contains(plain, "pool_reserved_bytes") || !strings.Contains(plain, "pool_available_bytes") {
		t.Fatal("a server without a reserve got a new metric family:\n" + plain)
	}
	with := export(50)
	for _, line := range []string{`mos_nodecontrol_pool_reserved_bytes{pool="tank"} 50`, `mos_nodecontrol_pool_reserved_bytes{pool="fast"} 0`, "# TYPE mos_nodecontrol_pool_reserved_bytes gauge"} {
		if !strings.Contains(with, line) {
			t.Fatalf("missing %q in:\n%s", line, with)
		}
	}
}

// Just after a start with no pool mounted, the answer says "not read yet",
// and the pools are looked for again at every sample, not once a minute.
func TestPoolsPendingJustAfterStart(t *testing.T) {
	h := newHost(t)
	s := h.sampler(Options{})
	h.begin(s)
	if c := s.Current(); !c.PoolsPending || len(c.Pools) != 0 {
		t.Fatalf("no pool yet, just started: %+v", c)
	}
	raw, _ := json.Marshal(s.Current())
	if !strings.Contains(string(raw), `"pools_pending":true`) || !strings.Contains(string(raw), `"pools":[]`) {
		t.Fatalf("%s", raw)
	}
	if !s.poolsPending() {
		t.Fatal("Run would not look again before the next minute")
	}
	// MOS mounts the pool; the next ten-second round finds it.
	h.write("proc/self/mountinfo", "40 30 8:17 / /mnt/tank rw - ext4 /dev/sdb1 rw\n")
	h.now = h.now.Add(FineStep)
	s.refreshPools()
	c := s.Current()
	if c.PoolsPending || len(c.Pools) != 1 || c.Pools[0].Name != "tank" {
		t.Fatalf("after the mount: %+v", c)
	}
	raw, _ = json.Marshal(c)
	if strings.Contains(string(raw), "pools_pending") {
		t.Fatalf("the flag is left out once the pools are read: %s", raw)
	}
}

// A server that really has no pool says so after the grace period.
func TestNoPoolsIsNotPendingForEver(t *testing.T) {
	h := newHost(t)
	s := h.sampler(Options{})
	h.begin(s)
	h.now = h.now.Add(PoolsGrace - FineStep - time.Second) // begin moved the clock one step
	s.Refresh()
	if !s.Current().PoolsPending {
		t.Fatal("still inside the grace period")
	}
	h.now = h.now.Add(time.Second)
	s.Refresh()
	if c := s.Current(); c.PoolsPending || len(c.Pools) != 0 {
		t.Fatalf("after the grace period an empty list means no pools: %+v", c)
	}
}

// The plugin's own pool is set but not mounted yet, while another pool is:
// the list is not complete, so it is still "not read yet".
func TestOwnPoolNotMountedYetIsPending(t *testing.T) {
	h := newHost(t)
	state := filepath.Join(h.root, "mnt/state")
	h.write("proc/self/mountinfo", "40 30 8:17 / /mnt/tank rw - ext4 /dev/sdb1 rw\n")
	s := h.sampler(Options{KnownPool: func() (string, string) { return "state", state }})
	h.begin(s)
	if c := s.Current(); !c.PoolsPending || len(c.Pools) != 1 {
		t.Fatalf("own pool missing just after start: %+v", c)
	}
	h.write("proc/self/mountinfo", "40 30 8:17 / /mnt/tank rw - ext4 /dev/sdb1 rw\n47 30 8:65 / "+state+" rw - ext4 /dev/sde1 rw\n")
	s.refreshPools()
	if c := s.Current(); c.PoolsPending || len(c.Pools) != 2 {
		t.Fatalf("own pool mounted: %+v", c)
	}
	// Saved history from before this start moves "history since" back; the
	// grace period is counted from this start all the same.
	h2 := newHost(t)
	s2 := h2.sampler(Options{})
	s2.mu.Lock()
	s2.since -= 86400
	s2.mu.Unlock()
	h2.begin(s2)
	if !s2.Current().PoolsPending {
		t.Fatal("restored history ended the grace period")
	}
}

// What a paired server sends is checked the same way.
func TestCleanDropsAReserveThatCannotBe(t *testing.T) {
	c := Current{PoolsPending: true, Pools: []Pool{
		{Name: "fine", Total: 1000, Available: 930, Reserved: 50},
		{Name: "too-big", Total: 1000, Available: 930, Reserved: 5000},
		{Name: "no-room", Total: 1000, Available: 930, Reserved: 71},
		{Name: "exact", Total: 1000, Available: 930, Reserved: 70},
	}}
	c.Clean()
	if got := []uint64{c.Pools[0].Reserved, c.Pools[1].Reserved, c.Pools[2].Reserved, c.Pools[3].Reserved}; got[0] != 50 || got[1] != 0 || got[2] != 0 || got[3] != 70 {
		t.Fatalf("%v", got)
	}
	if !c.PoolsPending {
		t.Fatal("the not-read-yet flag of a paired server was dropped")
	}
	for _, p := range c.Pools {
		if _, ok := p.UsedPercent(); !ok {
			t.Fatalf("a cleaned pool has no percentage: %+v", p)
		}
	}
}
