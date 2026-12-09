// Package usage reads each workload's CPU time and memory from the kernel's
// control groups (F-10, D-068). It reads only what the kernel already
// counts; a group it cannot find shows as unknown, never as zero.
package usage

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Max is the most workloads one answer carries.
const Max = 256

// Interval is how often the groups are read; ListEvery how often the list
// of workloads is read again.
const (
	Interval  = 10 * time.Second
	ListEvery = time.Minute
)

// Workload is one workload's usage. CPU is in cores (0.5 is half of one
// core); nil means not known yet or not readable, never zero.
type Workload struct {
	Kind   string   `json:"kind"`
	Name   string   `json:"name"`
	CPU    *float64 `json:"cpu_cores"`
	Memory *uint64  `json:"memory_bytes"`
}

// Target is one workload and its control groups: each entry lists the
// places one group may be, relative to the cgroup root; the first that
// exists is read.
type Target struct {
	Kind, Name string
	Groups     [][]string
}

// Options configure a Collector. Root replaces /sys/fs/cgroup in tests.
type Options struct {
	Root string
	List func(context.Context) []Target
	Now  func() time.Time
}

type last struct {
	usec uint64
	at   time.Time
}

// Collector keeps the latest reading of each workload.
type Collector struct {
	opts    Options
	mu      sync.Mutex
	answer  []Workload
	prev    map[string]last
	targets []Target
	listed  time.Time
}

func New(o Options) *Collector {
	if o.Root == "" {
		o.Root = "/sys/fs/cgroup"
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Collector{opts: o, prev: map[string]last{}, answer: []Workload{}}
}

// Run reads every Interval until ctx ends.
func (c *Collector) Run(ctx context.Context) {
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		c.Sample(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Answer returns the latest reading, sorted by kind and name.
func (c *Collector) Answer() []Workload {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Workload(nil), c.answer...)
}

// Sample reads every workload's groups once.
func (c *Collector) Sample(ctx context.Context) {
	now := c.opts.Now()
	if c.opts.List != nil && (c.targets == nil || now.Sub(c.listed) >= ListEvery) {
		c.targets, c.listed = c.opts.List(ctx), now
	}
	out := []Workload{}
	seen := map[string]bool{}
	for _, t := range c.targets {
		key := t.Kind + "/" + t.Name
		if seen[key] || len(out) >= Max {
			continue
		}
		seen[key] = true
		w := Workload{Kind: t.Kind, Name: t.Name}
		usec, mem, ok := c.read(t.Groups)
		if ok {
			m := mem
			w.Memory = &m
			if p, had := c.prev[key]; had && usec >= p.usec && now.After(p.at) {
				cores := float64(usec-p.usec) / 1e6 / now.Sub(p.at).Seconds()
				cores = float64(int64(cores*1000+0.5)) / 1000
				w.CPU = &cores
			}
			// A counter that goes back (the workload restarted) starts again.
			c.prev[key] = last{usec, now}
		} else {
			delete(c.prev, key)
		}
		out = append(out, w)
	}
	for key := range c.prev {
		if !seen[key] {
			delete(c.prev, key)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	c.mu.Lock()
	c.answer = out
	c.mu.Unlock()
}

// read sums CPU time and memory over the groups; false when any group is
// missing or unreadable.
func (c *Collector) read(groups [][]string) (uint64, uint64, bool) {
	if len(groups) == 0 {
		return 0, 0, false
	}
	var usec, mem uint64
	for _, places := range groups {
		dir := ""
		for _, p := range places {
			if strings.Contains(p, "..") || filepath.IsAbs(p) {
				continue
			}
			d := filepath.Join(c.opts.Root, p)
			if info, err := os.Lstat(d); err == nil && info.IsDir() {
				dir = d
				break
			}
		}
		if dir == "" {
			return 0, 0, false
		}
		u, ok := cpuUsec(filepath.Join(dir, "cpu.stat"))
		if !ok {
			return 0, 0, false
		}
		m, ok := number(filepath.Join(dir, "memory.current"))
		if !ok {
			return 0, 0, false
		}
		usec += u
		mem += m
	}
	return usec, mem, true
}

func cpuUsec(path string) (uint64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if fs := strings.Fields(sc.Text()); len(fs) == 2 && fs[0] == "usage_usec" {
			v, err := strconv.ParseUint(fs[1], 10, 64)
			return v, err == nil
		}
	}
	return 0, false
}

func number(path string) (uint64, bool) {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 64 {
		return 0, false
	}
	v, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	return v, err == nil
}

var (
	namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	containerID = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Clean keeps the valid entries of a list from another server.
func Clean(in []Workload) []Workload {
	out := []Workload{}
	for _, w := range in {
		if len(out) >= Max {
			break
		}
		if (w.Kind != "lxc" && w.Kind != "compose" && w.Kind != "docker") || !namePattern.MatchString(w.Name) {
			continue
		}
		if w.CPU != nil && (*w.CPU < 0 || *w.CPU > 4096 || *w.CPU != *w.CPU) {
			w.CPU = nil
		}
		out = append(out, w)
	}
	return out
}

// LXC is the target of a running LXC container (cgroup v2 layouts used by
// LXC 4 and later, the same paths as the move plan).
func LXC(name string) Target {
	return Target{Kind: "lxc", Name: name, Groups: [][]string{{"lxc.payload." + name, filepath.Join("lxc.payload", name)}}}
}

// Docker parses `docker ps --no-trunc --format '{{.ID}}\t{{.Names}}\t{{.Label "com.docker.compose.project"}}'`:
// containers of a Compose project MOS made (project label "compose_<name>")
// are summed under that project; others are listed by container name.
func Docker(out string) []Target {
	byKey := map[string]*Target{}
	var keys []string
	for _, line := range strings.Split(out, "\n") {
		fs := strings.Split(strings.TrimSpace(line), "\t")
		if len(fs) < 2 || !containerID.MatchString(fs[0]) {
			continue
		}
		kind, name := "docker", fs[1]
		if len(fs) >= 3 && strings.HasPrefix(fs[2], "compose_") {
			kind, name = "compose", strings.TrimPrefix(fs[2], "compose_")
		}
		if !namePattern.MatchString(name) {
			continue
		}
		key := kind + "/" + name
		t, ok := byKey[key]
		if !ok {
			t = &Target{Kind: kind, Name: name}
			byKey[key] = t
			keys = append(keys, key)
		}
		// cgroupfs and systemd drivers (the same paths as the move plan).
		t.Groups = append(t.Groups, []string{filepath.Join("docker", fs[0]), filepath.Join("system.slice", "docker-"+fs[0]+".scope")})
	}
	out2 := []Target{}
	for _, k := range keys {
		out2 = append(out2, *byKey[k])
	}
	return out2
}
