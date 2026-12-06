package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// host is a fixture /proc and /sys tree with a clock the test moves.
type host struct {
	t    *testing.T
	root string
	now  time.Time
}

func newHost(t *testing.T) *host {
	h := &host{t: t, root: testutil.TempDir(t), now: time.Unix(1_800_000_000, 0)}
	h.write("proc/loadavg", "0.52 1.25 2.00 3/456 7890\n")
	h.write("proc/meminfo", "MemTotal:       16000000 kB\nMemFree:         1000000 kB\nMemAvailable:   12000000 kB\nBuffers:          500000 kB\nCached:          2500000 kB\nSReclaimable:    1000000 kB\nSwapTotal:       4000000 kB\nSwapFree:        3000000 kB\n")
	h.write("proc/uptime", "86400.50 100000.00\n")
	h.write("proc/sys/kernel/osrelease", "6.12.0-test-amd64\n")
	h.write("proc/self/mountinfo", "")
	h.cpu([2]uint64{0, 0})
	h.net(nil)
	return h
}

func (h *host) write(rel, content string) {
	h.t.Helper()
	testutil.WriteFile(h.t, filepath.Join(h.root, rel), content)
}

// cpu writes /proc/stat with one line per core: {busy, idle} jiffies each.
func (h *host) cpu(cores ...[2]uint64) {
	var b strings.Builder
	var busy, idle uint64
	for _, c := range cores {
		busy, idle = busy+c[0], idle+c[1]
	}
	fmt.Fprintf(&b, "cpu  %d 0 0 %d 0 0 0 0 0 0\n", busy, idle)
	for i, c := range cores {
		fmt.Fprintf(&b, "cpu%d %d 0 0 %d 0 0 0 0 0 0\n", i, c[0], c[1])
	}
	b.WriteString("intr 12345" + strings.Repeat(" 0", 3000) + "\nctxt 99\nbtime 1700000000\n")
	h.write("proc/stat", b.String())
}

// net writes /proc/net/dev: interface name to {rx, tx} bytes.
func (h *host) net(counters map[string][2]uint64) {
	b := "Inter-|   Receive                                                |  Transmit\n face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n"
	for _, name := range []string{"lo", "eth0", "eth1", "br0", "docker0", "veth12ab"} {
		if c, ok := counters[name]; ok {
			b += fmt.Sprintf("%6s: %d 10 0 0 0 0 0 0 %d 20 0 0 0 0 0 0\n", name, c[0], c[1])
		}
	}
	h.write("proc/net/dev", b)
}

func (h *host) sampler(opts Options) *Sampler {
	opts.Root = h.root
	opts.Now = func() time.Time { return h.now }
	if opts.Statfs == nil {
		opts.Statfs = func(string) (uint64, uint64, error) { return 1000 << 30, 250 << 30, nil }
	}
	s := New(opts)
	h.t.Cleanup(s.r.close)
	return s
}

// step moves the clock ten seconds and takes one sample.
func (h *host) step(s *Sampler) {
	h.now = h.now.Add(FineStep)
	s.Sample()
}

func TestCPUMemoryLoadAndSwap(t *testing.T) {
	h := newHost(t)
	h.cpu([2]uint64{100, 900}, [2]uint64{100, 900})
	s := h.sampler(Options{})
	s.Refresh()
	s.r.prime()
	if s.Current() != nil {
		t.Fatal("one reading is not a sample yet")
	}
	// Core 0 was 75 % busy, core 1 idle: 37.5 % overall.
	h.cpu([2]uint64{400, 1000}, [2]uint64{100, 1300})
	h.step(s)
	c := s.Current()
	if c == nil || c.CPU != 37.5 || len(c.PerCore) != 2 || c.PerCore[0] != 75 || c.PerCore[1] != 0 {
		t.Fatalf("cpu = %+v", c)
	}
	if c.Load != [3]float32{0.52, 1.25, 2} {
		t.Fatal("load:", c.Load)
	}
	const kb = 1024
	if c.MemoryTotal != 16000000*kb || c.MemoryAvail != 12000000*kb || c.MemoryUsed != 4000000*kb || c.MemoryCache != 4000000*kb || c.SwapTotal != 4000000*kb || c.SwapUsed != 1000000*kb {
		t.Fatalf("memory = %+v", c)
	}
	if c.Temp != nil {
		t.Fatal("a host without a sensor reports no temperature")
	}
	if c.Uptime != 86400+10 {
		t.Fatal("uptime:", c.Uptime)
	}
	series := s.Series(Fine)
	if series.Len() != 1 || series.First != 1 || series.Cols["cpu"][0] != 37.5 || !math.IsNaN(float64(series.Cols["temp"][0])) {
		t.Fatalf("series = %+v", series)
	}
	if got := series.Cols["mem_used"][0]; got != float32(4000000*kb/(1<<20)) {
		t.Fatal("memory column is in MiB:", got)
	}
	raw, err := json.Marshal(series)
	if err != nil || !strings.Contains(string(raw), `"temp":[null]`) {
		t.Fatalf("an unknown temperature is null in JSON: %s %v", raw, err)
	}
	var back Series
	if err := json.Unmarshal(raw, &back); err != nil || !back.Valid() || !math.IsNaN(float64(back.Cols["temp"][0])) || back.Cols["cpu"][0] != 37.5 {
		t.Fatalf("round trip: %+v %v", back, err)
	}
}

func TestMissingSwapAndAvailableLines(t *testing.T) {
	h := newHost(t)
	h.write("proc/meminfo", "MemTotal: 8000 kB\nMemFree: 1000 kB\nBuffers: 500 kB\nCached: 1500 kB\n")
	s := h.sampler(Options{})
	s.Refresh()
	s.r.prime()
	h.step(s)
	c := s.Current()
	if c.SwapTotal != 0 || c.SwapUsed != 0 || c.MemoryAvail != 3000*1024 || c.MemoryUsed != 5000*1024 {
		t.Fatalf("%+v", c)
	}
	if s.Static().SwapTotal != 0 || s.Static().MemoryTotal != 8000*1024 {
		t.Fatalf("%+v", s.Static())
	}
}

func TestManyCores(t *testing.T) {
	h := newHost(t)
	cores := make([][2]uint64, 256)
	for i := range cores {
		cores[i] = [2]uint64{1000, 1000}
	}
	h.cpu(cores...)
	s := h.sampler(Options{})
	s.Refresh()
	s.r.prime()
	for i := range cores {
		cores[i] = [2]uint64{1000 + uint64(i), 2000 - uint64(i)}
	}
	h.cpu(cores...)
	h.step(s)
	c := s.Current()
	if len(c.PerCore) != 256 || c.PerCore[0] != 0 || c.PerCore[255] != 25.5 || c.PerCore[100] != 10 {
		t.Fatalf("%d cores, last %v", len(c.PerCore), c.PerCore[len(c.PerCore)-1])
	}
	// A core that goes offline disappears from the list.
	h.cpu(cores[:4]...)
	h.step(s)
	if got := len(s.Current().PerCore); got != 4 {
		t.Fatal("cores after hot-unplug:", got)
	}
}

func TestTemperatureSensors(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		want  float32
	}{
		"amd k10temp prefers Tdie": {map[string]string{
			"sys/class/hwmon/hwmon0/name": "nvme\n", "sys/class/hwmon/hwmon0/temp1_input": "30000\n",
			"sys/class/hwmon/hwmon1/name": "k10temp\n", "sys/class/hwmon/hwmon1/temp1_label": "Tctl\n", "sys/class/hwmon/hwmon1/temp1_input": "62500\n",
			"sys/class/hwmon/hwmon1/temp2_label": "Tdie\n", "sys/class/hwmon/hwmon1/temp2_input": "52500\n"}, 52.5},
		"amd k10temp with Tctl only": {map[string]string{
			"sys/class/hwmon/hwmon3/name": "k10temp\n", "sys/class/hwmon/hwmon3/temp1_label": "Tctl\n", "sys/class/hwmon/hwmon3/temp1_input": "48125\n"}, 48.1},
		"intel coretemp package": {map[string]string{
			"sys/class/hwmon/hwmon2/name": "coretemp\n", "sys/class/hwmon/hwmon2/temp2_label": "Core 0\n", "sys/class/hwmon/hwmon2/temp2_input": "41000\n",
			"sys/class/hwmon/hwmon2/temp1_label": "Package id 0\n", "sys/class/hwmon/hwmon2/temp1_input": "45000\n"}, 45},
		"zenpower": {map[string]string{"sys/class/hwmon/hwmon0/name": "zenpower\n", "sys/class/hwmon/hwmon0/temp1_input": "39000\n"}, 39},
		"thermal zone fallback": {map[string]string{
			"sys/class/hwmon/hwmon0/name": "acpitz\n", "sys/class/hwmon/hwmon0/temp1_input": "27800\n",
			"sys/class/thermal/thermal_zone0/type": "acpitz\n", "sys/class/thermal/thermal_zone0/temp": "27800\n",
			"sys/class/thermal/thermal_zone1/type": "x86_pkg_temp\n", "sys/class/thermal/thermal_zone1/temp": "55000\n"}, 55},
		"no sensor": {map[string]string{"sys/class/hwmon/hwmon0/name": "nvme\n", "sys/class/hwmon/hwmon0/temp1_input": "30000\n"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t)
			for rel, content := range tc.files {
				h.write(rel, content)
			}
			s := h.sampler(Options{})
			s.Refresh()
			s.r.prime()
			h.step(s)
			got := s.Current().Temp
			if tc.want == 0 {
				if got != nil {
					t.Fatal("unexpected temperature", *got)
				}
				return
			}
			if got == nil || *got != tc.want {
				t.Fatalf("temperature = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNetworkRates(t *testing.T) {
	h := newHost(t)
	for _, name := range []string{"eth0", "eth1"} {
		h.write("sys/class/net/"+name+"/device/vendor", "0x0000\n")
	}
	for _, name := range []string{"lo", "br0", "docker0", "veth12ab"} {
		h.write("sys/class/net/"+name+"/mtu", "1500\n")
	}
	h.write("sys/class/net/veth12ab/device/vendor", "0x0000\n") // never physical, whatever sysfs says
	h.net(map[string][2]uint64{"lo": {5000, 5000}, "eth0": {1000, 2000}, "eth1": {0, 0}, "br0": {1000, 2000}, "docker0": {7, 7}, "veth12ab": {9, 9}})
	primary := "br0"
	s := h.sampler(Options{Primary: func() string { return primary }, Virtual: func(n string) bool { return strings.HasPrefix(n, "veth") || strings.HasPrefix(n, "docker") }})
	s.Refresh()
	s.r.prime()
	h.net(map[string][2]uint64{"lo": {9000, 9000}, "eth0": {21000, 12000}, "eth1": {5000, 0}, "br0": {11000, 5000}, "docker0": {70000, 70000}, "veth12ab": {90000, 90000}})
	h.step(s)
	c := s.Current()
	// Primary is the bridge that holds the address; the sum is eth0 + eth1 only.
	if c.RxPrimary != 1000 || c.TxPrimary != 300 || c.RxAll != 2500 || c.TxAll != 1000 {
		t.Fatalf("rates = %+v", c)
	}
	// A counter that restarts reads as zero, not as a huge rate.
	h.net(map[string][2]uint64{"eth0": {10, 10}, "eth1": {5000, 0}, "br0": {10, 10}})
	h.step(s)
	if c := s.Current(); c.RxPrimary != 0 || c.RxAll != 0 {
		t.Fatalf("after reset = %+v", c)
	}
}

func TestStaticFacts(t *testing.T) {
	h := newHost(t)
	var cpuinfo strings.Builder
	for i := 0; i < 8; i++ {
		fmt.Fprintf(&cpuinfo, "processor\t: %d\nmodel name\t: Example CPU 9000 @ 3.00GHz\nphysical id\t: 0\ncore id\t\t: %d\n\n", i, i/2)
	}
	h.write("proc/cpuinfo", cpuinfo.String())
	for name, files := range map[string]map[string]string{
		"sda":     {"size": "1953525168\n", "queue/rotational": "1\n", "device/model": "EXAMPLE HDD 1TB  \n"},
		"sdb":     {"size": "500118192\n", "queue/rotational": "0\n", "device/model": "Example <SSD>/250\n"},
		"nvme0n1": {"size": "1000215216\n", "queue/rotational": "0\n", "device/model": "Example NVMe\n"},
		"sdc":     {"size": "0\n", "queue/rotational": "1\n"}, // empty card reader
		"loop0":   {"size": "8\n"}, "ram0": {"size": "8\n"}, "zram0": {"size": "8\n"}, "dm-0": {"size": "8\n"}, "md0": {"size": "8\n"}, "nbd0": {"size": "8\n"}, "sr0": {"size": "8\n"},
	} {
		for rel, content := range files {
			h.write("sys/block/"+name+"/"+rel, content)
		}
	}
	s := h.sampler(Options{})
	s.Refresh()
	st := s.Static()
	if st.CPUModel != "Example CPU 9000 @ 3.00GHz" || st.Sockets != 1 || st.Cores != 4 || st.Threads != 8 || st.Kernel != "6.12.0-test-amd64" || st.BootTime != h.now.Unix()-86400 {
		t.Fatalf("static = %+v", st)
	}
	want := []Disk{{"nvme0n1", 1000215216 * 512, "nvme", "Example NVMe"}, {"sda", 1953525168 * 512, "hdd", "EXAMPLE HDD 1TB"}, {"sdb", 500118192 * 512, "ssd", "Example SSD250"}}
	if len(st.Disks) != len(want) {
		t.Fatalf("disks = %+v", st.Disks)
	}
	for i := range want {
		if st.Disks[i] != want[i] {
			t.Fatalf("disk %d = %+v, want %+v", i, st.Disks[i], want[i])
		}
	}
}

func TestPoolsAreNamesOnly(t *testing.T) {
	h := newHost(t)
	state := filepath.Join(h.root, "elsewhere/pool")
	h.write("proc/self/mountinfo", strings.Join([]string{
		"30 1 8:1 / / rw - ext4 /dev/sda1 rw",
		"40 30 8:17 / /mnt/tank rw - xfs /dev/sdb1 rw",
		"41 30 0:50 / /mnt/media rw - fuse.mergerfs media rw",
		"42 30 0:51 / /mnt/scratch rw - tmpfs tmpfs rw",
		"43 30 0:52 / /mnt/remotes/server/share rw - cifs //server/share rw",
		"44 30 0:53 / /mnt/share rw - nfs4 server:/share rw",
		"45 30 8:33 / /var/mergerfs/media/disk1 rw - xfs /dev/sdc1 rw",
		"46 30 8:49 / /mnt/my\\040pool rw - btrfs /dev/sdd1 rw",
		"47 30 8:65 / " + state + " rw - ext4 /dev/sde1 rw",
	}, "\n")+"\n")
	var asked []string
	s := h.sampler(Options{
		KnownPool: func() (string, string) { return "state", state },
		Statfs: func(path string) (uint64, uint64, error) {
			asked = append(asked, path)
			return 100, 40, nil
		},
	})
	s.Refresh()
	s.r.prime()
	h.step(s)
	var names []string
	for _, p := range s.Current().Pools {
		names = append(names, p.Name)
		if p.Total != 100 || p.Available != 40 {
			t.Fatalf("%+v", p)
		}
	}
	if got := strings.Join(names, ","); got != "media,my pool,state,tank" {
		t.Fatal("pools:", got)
	}
	for _, path := range asked {
		if strings.Contains(path, "share") || strings.Contains(path, "scratch") || strings.Contains(path, "mergerfs/") {
			t.Fatal("asked a filesystem that is not a pool:", path)
		}
	}
}

func TestRingWrapAndCursors(t *testing.T) {
	h := newHost(t)
	s := h.sampler(Options{})
	s.Refresh()
	s.r.prime()
	busy := uint64(0)
	for i := 0; i < FineLen+25; i++ {
		busy += 10
		h.cpu([2]uint64{busy, uint64(i+1)*1000 - busy})
		h.step(s)
	}
	all := s.Series(Fine)
	if all.Len() != FineLen || all.First != 26 || all.Last() != FineLen+25 || !all.Full {
		t.Fatalf("ring: len %d first %d last %d", all.Len(), all.First, all.Last())
	}
	for i := 1; i < all.Len(); i++ {
		if all.T[i] != all.T[i-1]+10 {
			t.Fatal("points out of order at", i)
		}
	}
	// A cursor inside the ring returns only newer points.
	delta := all.Since(all.Last() - 3)
	if delta.Full || delta.Len() != 3 || delta.First != all.Last()-2 || delta.T[2] != all.T[all.Len()-1] || len(delta.Cols["cpu"]) != 3 {
		t.Fatalf("delta: %+v", delta)
	}
	// Up to date: nothing new.
	if d := all.Since(all.Last()); d.Full || d.Len() != 0 || d.First != all.Last()+1 {
		t.Fatalf("empty delta: %+v", d)
	}
	// A cursor older than the ring, no cursor, and a cursor from a previous
	// run (ahead of this ring) all return the whole ring.
	for _, seq := range []uint64{0, 3, 24, all.Last() + 1, 1 << 40} {
		if d := all.Since(seq); !d.Full || d.Len() != FineLen || d.First != 26 {
			t.Fatalf("cursor %d: full %v len %d", seq, d.Full, d.Len())
		}
	}
	// The oldest point still held is a valid cursor.
	if d := all.Since(25); d.Full && d.Len() != FineLen {
		t.Fatalf("cursor at the ring's edge: %+v", d)
	}

	// Merging deltas on the receiving side rebuilds the same ring.
	var cache Series
	cache.Append(all.Since(0), FineLen)
	for i := 0; i < 7; i++ {
		busy += 10
		h.cpu([2]uint64{busy, 1})
		h.step(s)
		cache.Append(s.Series(Fine).Since(cache.Last()), FineLen)
	}
	now := s.Series(Fine)
	if cache.Len() != FineLen || cache.First != now.First || cache.T[0] != now.T[0] || cache.T[FineLen-1] != now.T[FineLen-1] {
		t.Fatalf("merged cache: first %d/%d", cache.First, now.First)
	}
	for name, col := range now.Cols {
		for i := range col {
			if a, b := col[i], cache.Cols[name][i]; a != b && !(a != a && b != b) {
				t.Fatalf("column %s differs at %d", name, i)
			}
		}
	}
	// A run that does not continue the cache replaces it.
	gap := now.Since(now.Last() - 1)
	gap.First += 5
	cache.Append(gap, FineLen)
	if cache.Len() != 1 || cache.First != gap.First {
		t.Fatal("a gap must replace the cache")
	}
}

func TestCoarseAverages(t *testing.T) {
	h := newHost(t)
	h.write("sys/class/hwmon/hwmon0/name", "coretemp\n")
	h.write("sys/class/hwmon/hwmon0/temp1_input", "40000\n")
	s := h.sampler(Options{})
	s.Refresh()
	s.r.prime()
	// Six samples: 10, 20, 30, 40, 50, 90 % busy; temperature 40 to 45.
	busy, total := uint64(0), uint64(0)
	for i, pct := range []uint64{10, 20, 30, 40, 50, 90} {
		busy, total = busy+pct, total+100
		h.cpu([2]uint64{busy, total - busy})
		h.write("sys/class/hwmon/hwmon0/temp1_input", fmt.Sprintf("%d\n", 40000+1000*i))
		if got := s.Series(Coarse).Len(); got != 0 {
			t.Fatal("coarse point before six samples:", got)
		}
		h.step(s)
	}
	c := s.Series(Coarse)
	if c.Len() != 1 || c.First != 1 || c.Step != 60 || c.Res != Coarse {
		t.Fatalf("coarse: %+v", c)
	}
	if c.Cols["cpu"][0] != 40 || c.Cols["cpu_max"][0] != 90 || c.Cols["temp"][0] != 42.5 || c.Cols["load1"][0] != 0.52 || c.T[0] != h.now.Unix() {
		t.Fatalf("coarse values: cpu %v max %v temp %v load %v", c.Cols["cpu"][0], c.Cols["cpu_max"][0], c.Cols["temp"][0], c.Cols["load1"][0])
	}
	if _, ok := s.Series(Fine).Cols["cpu_max"]; ok {
		t.Fatal("fine history has no separate maximum")
	}
	for i := 0; i < CoarsePer*(CoarseLen+3); i++ {
		h.step(s)
	}
	if c := s.Series(Coarse); c.Len() != CoarseLen || c.First != 5 {
		t.Fatalf("coarse ring wrap: len %d first %d", c.Len(), c.First)
	}
}

func TestSeriesFromAnotherServerIsChecked(t *testing.T) {
	ok := Series{Res: Fine, First: 5, T: []int64{1, 2}, Cols: map[string]Column{"cpu": {1, 2}, "surprise": {1, 2}}}
	if !ok.Valid() || len(ok.Cols) != 1 {
		t.Fatal("unknown columns are dropped:", ok.Cols)
	}
	for name, bad := range map[string]Series{
		"ragged column": {Res: Fine, First: 5, T: []int64{1, 2}, Cols: map[string]Column{"cpu": {1}}},
		"too long":      {Res: Fine, First: 5, T: make([]int64, FineLen+1)},
		"unknown ring":  {Res: "hourly", First: 5, T: []int64{1}},
		"no sequence":   {Res: Coarse, T: []int64{1}},
	} {
		if bad.Valid() {
			t.Fatal("accepted:", name)
		}
	}
	st := Static{Kernel: "6.1/../../etc", CPUModel: "<b>cpu</b>", Threads: 1 << 30, Disks: []Disk{{Name: "sd/a", Kind: "floppy", Model: "x\ny"}}}
	st.Clean()
	if st.Kernel != "6.1....etc" || st.CPUModel != "bcpub" || st.Threads != 4096 || st.Disks[0] != (Disk{Name: "sda", Model: "xy"}) {
		t.Fatalf("%+v", st)
	}
}

// The output of a sampler never contains a path, an address or an interface
// name, whatever the host looks like.
func TestOutputHasNoPathsAddressesOrInterfaceNames(t *testing.T) {
	h := newHost(t)
	h.write("sys/class/net/enp3s0/device/vendor", "0x0000\n")
	h.write("proc/self/mountinfo", "40 30 8:17 / /mnt/tank rw - xfs /dev/sdb1 rw\n")
	h.net(map[string][2]uint64{"eth0": {1, 1}})
	s := h.sampler(Options{Primary: func() string { return "enp3s0" }, KnownPool: func() (string, string) { return "tank", "/mnt/tank" }})
	s.Refresh()
	s.r.prime()
	h.step(s)
	raw, err := json.Marshal(map[string]any{"static": s.Static(), "current": s.Current(), "series": s.Series(Fine)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"name":"tank"`) {
		t.Fatalf("pool missing: %s", raw)
	}
	for what, re := range map[string]string{"a path": `/`, "an IPv4 address": `\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`, "an interface name": `enp3s0|eth0|"lo"`, "a mount path": `mnt`} {
		if found := regexp.MustCompile(re).FindString(string(raw)); found != "" {
			t.Fatalf("output contains %s (%q): %s", what, found, raw)
		}
	}
}

// On the real host the ten-second sample allocates nothing.
func TestSampleDoesNotAllocate(t *testing.T) {
	if _, err := os.Stat("/proc/stat"); err != nil {
		t.Skip("no /proc")
	}
	s := New(Options{})
	defer s.r.close()
	s.Refresh()
	s.r.prime()
	for i := 0; i < 3; i++ {
		s.Sample()
	}
	if got := testing.AllocsPerRun(50, s.Sample); got != 0 {
		t.Fatalf("Sample allocates %v times per call", got)
	}
	if s.Current() == nil || s.Current().MemoryTotal == 0 || len(s.Current().PerCore) == 0 {
		t.Fatalf("no reading from the real host: %+v", s.Current())
	}
}

func TestRunStopsWithItsContext(t *testing.T) {
	h := newHost(t)
	s := h.sampler(Options{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func BenchmarkSample(b *testing.B) {
	s := New(Options{})
	defer s.r.close()
	s.Refresh()
	s.r.prime()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s.Sample()
	}
}

func BenchmarkRefresh(b *testing.B) {
	s := New(Options{})
	defer s.r.close()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		s.Refresh()
	}
}

// TestSoak runs the sampler alone, exactly as the agent runs it, and reports
// what it cost. It binds no port. Set NC_SOAK to a duration (for example
// 10m) to run it; it is skipped otherwise.
func TestSoak(t *testing.T) {
	d, err := time.ParseDuration(os.Getenv("NC_SOAK"))
	if err != nil || d <= 0 {
		t.Skip("set NC_SOAK=10m to run")
	}
	rss := func() int {
		b, _ := os.ReadFile("/proc/self/status")
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				var kb int
				fmt.Sscanf(strings.TrimPrefix(line, "VmRSS:"), "%d", &kb)
				return kb
			}
		}
		return 0
	}
	cpu := func() time.Duration {
		var u syscall.Rusage
		_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
		return time.Duration(u.Utime.Nano() + u.Stime.Nano())
	}
	time.Sleep(2 * time.Second) // let the test binary settle
	rss0, cpu0, start := rss(), cpu(), time.Now()
	s := New(Options{})
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	s.Run(ctx)
	used, elapsed := cpu()-cpu0, time.Since(start)
	t.Logf("soak %s: %d fine points, %d coarse; CPU time %s = %.4f %% of one core; RSS %d kB -> %d kB (+%d kB)",
		elapsed.Round(time.Second), s.Series(Fine).Len(), s.Series(Coarse).Len(), used, 100*used.Seconds()/elapsed.Seconds(), rss0, rss(), rss()-rss0)
}

func TestEmptySeriesEncodesAnEmptyList(t *testing.T) {
	held := &Series{}
	held.Append(&Series{Res: Fine, Step: 10, First: 1, Full: true, T: []int64{100, 110}, Cols: map[string]Column{"cpu": {1, 2}}}, FineLen)
	copied := &Series{}
	copied.Append(held.Since(held.Last()), FineLen)
	for name, s := range map[string]*Series{"zero value": {}, "never filled": (&Series{}).Since(0), "nothing new": held.Since(held.Last()), "copy of nothing new": copied} {
		raw, err := json.Marshal(s)
		if err != nil || !strings.Contains(string(raw), `"t":[]`) {
			t.Errorf("%s encodes as %s (%v), want an empty list of times", name, raw, err)
		}
	}
}

// Steal time (a virtual machine waiting for its host) is counted in "busy",
// as before, and also reported on its own.
func TestCPUStealIsReportedSeparately(t *testing.T) {
	h := newHost(t)
	stat := func(user, idle, steal uint64) {
		h.write("proc/stat", fmt.Sprintf("cpu  %d 0 0 %d 0 0 0 %d 0 0\ncpu0 %d 0 0 %d 0 0 0 %d 0 0\nbtime 1700000000\n", user, idle, steal, user, idle, steal))
	}
	stat(100, 900, 0)
	s := h.sampler(Options{})
	s.Refresh()
	s.r.prime()
	// 1000 more jiffies: 200 user, 550 idle, 250 stolen.
	stat(300, 1450, 250)
	h.step(s)
	c := s.Current()
	if c == nil || c.CPU != 45 || c.CPUSteal != 25 {
		t.Fatalf("busy and steal = %+v", c)
	}
	raw, _ := json.Marshal(c)
	if !strings.Contains(string(raw), `"cpu_steal":25`) {
		t.Fatal("steal missing from the answer:", string(raw))
	}
	// No steal: the field is left out, so nothing changes for a physical server.
	stat(400, 2350, 250)
	h.step(s)
	raw, _ = json.Marshal(s.Current())
	if strings.Contains(string(raw), "cpu_steal") {
		t.Fatal("zero steal should be omitted:", string(raw))
	}
	// A peer cannot send a nonsense value.
	bad := Current{CPUSteal: 5000}
	bad.Clean()
	if bad.CPUSteal != 100 {
		t.Fatal("steal not bounded:", bad.CPUSteal)
	}
	nan := Current{CPUSteal: float32(math.NaN())}
	nan.Clean()
	if nan.CPUSteal != 0 {
		t.Fatal("NaN steal kept")
	}
}
