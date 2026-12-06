// Package metrics samples this server's CPU, memory, network, temperature and
// pool space from /proc and /sys and keeps a short history in memory.
//
// Nothing here touches the boot disk or the network. History lives in two
// fixed rings (one hour at 10 seconds, 24 hours at one minute) and is lost
// when the agent stops. One goroutine with one ticker does all the work; the
// ten-second sample reuses its buffers and file descriptors and allocates
// nothing.
package metrics

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"sync"
	"time"
)

const (
	// FineStep is the sampling interval; FineLen points cover one hour.
	FineStep = 10 * time.Second
	FineLen  = 360
	// Every CoarsePer fine samples become one coarse point; CoarseLen points
	// cover 24 hours.
	CoarsePer = 6
	CoarseLen = 1440
	// Static facts are read again after this many fine samples (one hour).
	staticEvery = 360

	Fine   = "fine"
	Coarse = "coarse"

	// Two longer rings are filled from the one-minute ring: LongPer one-minute
	// points make one five-minute point (LongLen cover 7 days), HourPer make
	// one hourly point (HourLen cover 90 days).
	Long    = "5m"
	LongPer = 5
	LongLen = 2016
	Hour    = "1h"
	HourPer = 60
	HourLen = 2160
)

// Resolutions lists every history resolution, shortest step first.
var Resolutions = []string{Fine, Coarse, Long, Hour}

// LongHistory is what a server offers beyond the two rings 0.9.14 knows.
var LongHistory = []string{Long, Hour}

// Limit is the number of points the ring of a resolution holds, or 0 for an
// unknown resolution.
func Limit(res string) int {
	switch res {
	case Fine:
		return FineLen
	case Coarse:
		return CoarseLen
	case Long:
		return LongLen
	case Hour:
		return HourLen
	}
	return 0
}

// Step is the time between two points of a resolution.
func Step(res string) time.Duration {
	switch res {
	case Coarse:
		return CoarsePer * FineStep
	case Long:
		return LongPer * CoarsePer * FineStep
	case Hour:
		return HourPer * CoarsePer * FineStep
	}
	return FineStep
}

// Static holds facts that rarely change. It carries no addresses, interface
// names or paths.
type Static struct {
	Kernel      string `json:"kernel,omitempty"`
	Arch        string `json:"arch,omitempty"`
	CPUModel    string `json:"cpu_model,omitempty"`
	Sockets     int    `json:"sockets,omitempty"`
	Cores       int    `json:"cores,omitempty"`
	Threads     int    `json:"threads"`
	MemoryTotal uint64 `json:"memory_total_bytes"`
	SwapTotal   uint64 `json:"swap_total_bytes"`
	BootTime    int64  `json:"boot_time,omitempty"`
	Disks       []Disk `json:"disks"`
}

// Disk is one physical disk: its kernel name, size and kind (hdd, ssd, nvme).
type Disk struct {
	Name  string `json:"name"`
	Size  uint64 `json:"size_bytes"`
	Kind  string `json:"kind"`
	Model string `json:"model,omitempty"`
}

// Pool is one pool's space. Name is the last element of its mount point.
type Pool struct {
	Name      string `json:"name"`
	Total     uint64 `json:"total_bytes"`
	Available uint64 `json:"available_bytes"`
}

// Current is the latest sample, with the per-core detail history leaves out.
type Current struct {
	Time   int64   `json:"t"`
	Uptime int64   `json:"uptime_seconds"`
	CPU    float32 `json:"cpu"`
	// CPUSteal is the part of CPU that the host took from this virtual
	// machine. It is included in CPU and left out when zero.
	CPUSteal    float32    `json:"cpu_steal,omitempty"`
	PerCore     []float32  `json:"per_core"`
	Load        [3]float32 `json:"load"`
	MemoryTotal uint64     `json:"memory_total_bytes"`
	MemoryUsed  uint64     `json:"memory_used_bytes"`
	MemoryCache uint64     `json:"memory_cached_bytes"`
	MemoryAvail uint64     `json:"memory_available_bytes"`
	SwapTotal   uint64     `json:"swap_total_bytes"`
	SwapUsed    uint64     `json:"swap_used_bytes"`
	RxPrimary   uint64     `json:"rx_primary"` // bytes per second
	TxPrimary   uint64     `json:"tx_primary"`
	RxAll       uint64     `json:"rx_all"`
	TxAll       uint64     `json:"tx_all"`
	Temp        *float32   `json:"temp_c"`
	Pools       []Pool     `json:"pools"`
}

// Column is one history series. An unknown value (no temperature sensor) is
// NaN in memory and null in JSON.
type Column []float32

func (c Column) MarshalJSON() ([]byte, error) {
	b := make([]byte, 0, 2+6*len(c))
	b = append(b, '[')
	for i, v := range c {
		if i > 0 {
			b = append(b, ',')
		}
		if f := float64(v); math.IsNaN(f) || math.IsInf(f, 0) {
			b = append(b, "null"...)
		} else {
			b = strconv.AppendFloat(b, f, 'f', -1, 32)
		}
	}
	return append(b, ']'), nil
}

func (c *Column) UnmarshalJSON(b []byte) error {
	var raw []*float32
	if err := jsonUnmarshal(b, &raw); err != nil {
		return err
	}
	out := make(Column, len(raw))
	for i, v := range raw {
		if v == nil {
			out[i] = float32(math.NaN())
		} else {
			out[i] = *v
		}
	}
	*c = out
	return nil
}

// Column names. Memory is in MiB, network in bytes per second, CPU in percent
// busy, temperature in degrees Celsius.
var columns = []string{"cpu", "cpu_max", "load1", "load5", "load15", "mem_used", "mem_cached", "mem_avail", "swap_used", "rx", "tx", "rx_all", "tx_all", "temp"}

// Series is a run of consecutive history points in columns. First is the
// sequence number of the first point; Full says the whole ring was returned
// and not only the points after a cursor.
type Series struct {
	Res   string            `json:"res"`
	Step  int               `json:"step"`
	First uint64            `json:"first_seq"`
	Full  bool              `json:"full"`
	T     []int64           `json:"t"`
	Cols  map[string]Column `json:"cols"`
}

// MarshalJSON writes a series without points as empty lists, never null. A
// page appends whatever it is given, and an answer with nothing new is the
// usual case for a paired server between two of its samples.
func (s Series) MarshalJSON() ([]byte, error) {
	type plain Series
	out := plain(s)
	if out.T == nil {
		out.T = []int64{}
	}
	if out.Cols == nil {
		out.Cols = map[string]Column{}
	}
	return json.Marshal(out)
}

// Len is the number of points; Last the sequence number of the newest one.
func (s *Series) Len() int { return len(s.T) }
func (s *Series) Last() uint64 {
	if len(s.T) == 0 {
		return 0
	}
	return s.First + uint64(len(s.T)) - 1
}

// Since returns the points after sequence number seq. A cursor of zero, one
// older than the series, or one from the future returns everything.
func (s *Series) Since(seq uint64) *Series {
	out := &Series{Res: s.Res, Step: s.Step, First: s.First, Full: true, T: s.T, Cols: s.Cols}
	if seq == 0 || len(s.T) == 0 || seq+1 < s.First || seq > s.Last() {
		return out
	}
	skip := int(seq + 1 - s.First)
	out.First, out.Full, out.T = seq+1, false, s.T[skip:]
	out.Cols = make(map[string]Column, len(s.Cols))
	for name, col := range s.Cols {
		out.Cols[name] = col[skip:]
	}
	return out
}

// Valid reports whether a series received from another server has the right
// shape: known columns only, every column as long as the time column, and no
// more points than a ring holds. Unknown columns are dropped.
func (s *Series) Valid() bool {
	limit := Limit(s.Res)
	if limit == 0 {
		return false
	}
	if len(s.T) > limit || (len(s.T) > 0 && s.First == 0) {
		return false
	}
	known := make(map[string]Column, len(columns))
	for _, name := range columns {
		if col, ok := s.Cols[name]; ok {
			if len(col) != len(s.T) {
				return false
			}
			known[name] = col
		}
	}
	s.Cols = known
	return true
}

// Append merges a newer run into s, keeping at most limit points. A full run,
// or one that does not continue s exactly, replaces it.
func (s *Series) Append(next *Series, limit int) {
	if next.Full || len(s.T) == 0 || next.First != s.Last()+1 {
		s.Res, s.Step, s.First, s.Full = next.Res, next.Step, next.First, true
		s.T = append([]int64(nil), next.T...)
		s.Cols = make(map[string]Column, len(next.Cols))
		for name, col := range next.Cols {
			s.Cols[name] = append(Column(nil), col...)
		}
	} else {
		s.T = append(s.T, next.T...)
		for name, col := range s.Cols {
			add, ok := next.Cols[name]
			if !ok {
				add = make(Column, len(next.T))
				for i := range add {
					add[i] = float32(math.NaN())
				}
			}
			s.Cols[name] = append(col, add...)
		}
	}
	if drop := len(s.T) - limit; drop > 0 {
		s.First += uint64(drop)
		s.T = append([]int64(nil), s.T[drop:]...)
		for name, col := range s.Cols {
			s.Cols[name] = append(Column(nil), col[drop:]...)
		}
	}
}

// point is one ring slot.
type point struct {
	t                                  int64
	cpu, cpuMax                        float32
	load                               [3]float32
	memUsed, memCached, memAvail, swap float32 // MiB
	rx, tx, rxAll, txAll               float32 // bytes per second
	temp                               float32 // NaN when unknown
}

type ring struct {
	points []point
	next   uint64 // sequence number the next point gets; the first is 1
}

func (r *ring) add(p point) {
	r.next++
	r.points[(r.next-1)%uint64(len(r.points))] = p
}

func (r *ring) series(res string, step time.Duration) *Series {
	n := int(min(r.next, uint64(len(r.points))))
	s := &Series{Res: res, Step: int(step / time.Second), First: r.next - uint64(n) + 1, Full: true, T: make([]int64, n), Cols: make(map[string]Column, len(columns))}
	for _, name := range columns {
		if name == "cpu_max" && res == Fine {
			continue
		}
		s.Cols[name] = make(Column, n)
	}
	for i := 0; i < n; i++ {
		p := &r.points[(s.First+uint64(i)-1)%uint64(len(r.points))]
		s.T[i] = p.t
		s.Cols["cpu"][i], s.Cols["load1"][i], s.Cols["load5"][i], s.Cols["load15"][i] = p.cpu, p.load[0], p.load[1], p.load[2]
		s.Cols["mem_used"][i], s.Cols["mem_cached"][i], s.Cols["mem_avail"][i], s.Cols["swap_used"][i] = p.memUsed, p.memCached, p.memAvail, p.swap
		s.Cols["rx"][i], s.Cols["tx"][i], s.Cols["rx_all"][i], s.Cols["tx_all"][i] = p.rx, p.tx, p.rxAll, p.txAll
		s.Cols["temp"][i] = p.temp
		if res != Fine {
			s.Cols["cpu_max"][i] = p.cpuMax
		}
	}
	if n == 0 {
		s.First = 0
	}
	return s
}

// Options configures a Sampler. The zero value samples the real host.
type Options struct {
	// Root replaces "/" so tests can read a fixture tree.
	Root string
	// MountInfo is the mount table to read pools from (default
	// Root/proc/self/mountinfo).
	MountInfo string
	// Primary returns the name of the interface that holds the cluster
	// address, or "". It is asked once a minute.
	Primary func() string
	// Virtual reports interfaces that are never physical (container bridges
	// and the like).
	Virtual func(name string) bool
	// KnownPool returns the pool this plugin uses (name and mount path), so
	// it is listed even when it is not under /mnt.
	KnownPool func() (name, path string)
	// Statfs replaces the filesystem capacity call in tests.
	Statfs func(path string) (total, available uint64, err error)
	Now    func() time.Time
}

// Sampler owns the rings. Create one with New and start it with Run.
type Sampler struct {
	opts  Options
	epoch string
	since int64

	mu      sync.Mutex
	static  Static
	fine    ring
	coarse  ring
	long    ring
	hour    ring
	current Current
	have    bool

	r reader // used only by the sampling goroutine
}

// New returns a sampler that has read nothing yet.
func New(opts Options) *Sampler {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Root == "" {
		opts.Root = "/"
	}
	if opts.MountInfo == "" {
		opts.MountInfo = join(opts.Root, "proc/self/mountinfo")
	}
	if opts.Statfs == nil {
		opts.Statfs = statfs
	}
	now := opts.Now()
	s := &Sampler{opts: opts, epoch: strconv.FormatInt(now.UnixNano(), 36), since: now.Unix()}
	s.fine.points, s.coarse.points = make([]point, FineLen), make([]point, CoarseLen)
	s.long.points, s.hour.points = make([]point, LongLen), make([]point, HourLen)
	s.r.init(opts)
	return s
}

// Epoch identifies this run of the sampler. Sequence numbers restart with it.
func (s *Sampler) Epoch() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.epoch
}

// Since is when this run's history starts (Unix seconds).
func (s *Sampler) Since() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.since
}

// Run samples until ctx ends. It reads the static facts, takes a first
// sample after a second (CPU and network need two readings), then one every
// ten seconds.
func (s *Sampler) Run(ctx context.Context) {
	defer s.r.close()
	s.Refresh()
	s.r.prime()
	first := time.NewTimer(time.Second)
	defer first.Stop()
	select {
	case <-ctx.Done():
		return
	case <-first.C:
	}
	s.Sample()
	tick := time.NewTicker(FineStep)
	defer tick.Stop()
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if n%CoarsePer == 0 {
			s.Refresh()
		}
		s.Sample()
	}
}

// Refresh re-reads what changes slowly: pools, the interface lists, the
// temperature sensor and, once an hour, the static facts. Run calls it once a
// minute; unlike Sample it may allocate.
func (s *Sampler) Refresh() {
	s.r.slow++
	pools := s.r.pools()
	s.r.interfaces()
	s.r.findTemp()
	var st *Static
	if s.r.slow == 1 || s.r.slow%(staticEvery/CoarsePer) == 0 {
		v := s.r.static()
		st = &v
	}
	s.mu.Lock()
	s.current.Pools = pools
	if st != nil {
		s.static = *st
	}
	s.mu.Unlock()
}

// Sample takes one reading and stores it. Run calls it every ten seconds.
func (s *Sampler) Sample() {
	now := s.opts.Now()
	raw, ok := s.r.read(now)
	if !ok {
		return
	}
	s.mu.Lock()
	s.fine.add(raw.point)
	if s.fine.next%CoarsePer == 0 {
		s.coarse.add(s.average())
		if s.coarse.next%LongPer == 0 {
			s.long.add(s.coarse.fold(LongPer, CoarsePer*FineStep))
		}
		if s.coarse.next%HourPer == 0 {
			s.hour.add(s.coarse.fold(HourPer, CoarsePer*FineStep))
		}
	}
	c := &s.current
	c.Time, c.CPU, c.CPUSteal, c.Load = raw.t, raw.cpu, s.r.steal, raw.load
	c.PerCore = append(c.PerCore[:0], s.r.perCore...)
	c.MemoryTotal, c.MemoryUsed, c.MemoryCache, c.MemoryAvail = raw.memTotal, raw.memUsedB, raw.memCachedB, raw.memAvailB
	c.SwapTotal, c.SwapUsed = raw.swapTotal, raw.swapUsedB
	c.RxPrimary, c.TxPrimary, c.RxAll, c.TxAll = uint64(raw.rx), uint64(raw.tx), uint64(raw.rxAll), uint64(raw.txAll)
	s.have = true
	s.mu.Unlock()
}

// average folds the last CoarsePer fine points into one coarse point. The
// caller holds the lock.
func (s *Sampler) average() point {
	var out point
	temps := 0
	for i := uint64(0); i < CoarsePer; i++ {
		p := &s.fine.points[(s.fine.next-1-i)%FineLen]
		if i == 0 {
			out.t = p.t
		}
		out.cpu += p.cpu
		out.cpuMax = max(out.cpuMax, p.cpu)
		for j := range out.load {
			out.load[j] += p.load[j]
		}
		out.memUsed, out.memCached, out.memAvail, out.swap = out.memUsed+p.memUsed, out.memCached+p.memCached, out.memAvail+p.memAvail, out.swap+p.swap
		out.rx, out.tx, out.rxAll, out.txAll = out.rx+p.rx, out.tx+p.tx, out.rxAll+p.rxAll, out.txAll+p.txAll
		if p.temp == p.temp { // not NaN
			out.temp += p.temp
			temps++
		}
	}
	const n = CoarsePer
	out.cpu, out.memUsed, out.memCached, out.memAvail, out.swap = round1(out.cpu/n), round0(out.memUsed/n), round0(out.memCached/n), round0(out.memAvail/n), round0(out.swap/n)
	out.rx, out.tx, out.rxAll, out.txAll = round0(out.rx/n), round0(out.tx/n), round0(out.rxAll/n), round0(out.txAll/n)
	for j := range out.load {
		out.load[j] = round2(out.load[j] / n)
	}
	if temps > 0 {
		out.temp = round1(out.temp / float32(temps))
	} else {
		out.temp = float32(math.NaN())
	}
	return out
}

// fold averages the newest n points of a one-minute ring into one point of a
// longer ring. cpuMax stays the highest ten-second reading of the span.
// Points older than the span are left out: after a restart the ring holds
// points from before it (restored from the pool), and an average across the
// time the server was off would describe neither side.
func (r *ring) fold(n int, step time.Duration) point {
	var out point
	have := int(min(r.next, uint64(len(r.points))))
	count, temps := 0, 0
	for i := 0; i < n && i < have; i++ {
		p := &r.points[(r.next-1-uint64(i))%uint64(len(r.points))]
		if i == 0 {
			out.t = p.t
		} else if out.t-p.t > int64(n)*int64(step/time.Second)+int64(step/time.Second)/2 {
			break
		}
		count++
		out.cpu += p.cpu
		out.cpuMax = max(out.cpuMax, p.cpuMax)
		for j := range out.load {
			out.load[j] += p.load[j]
		}
		out.memUsed, out.memCached, out.memAvail, out.swap = out.memUsed+p.memUsed, out.memCached+p.memCached, out.memAvail+p.memAvail, out.swap+p.swap
		out.rx, out.tx, out.rxAll, out.txAll = out.rx+p.rx, out.tx+p.tx, out.rxAll+p.rxAll, out.txAll+p.txAll
		if p.temp == p.temp { // not NaN
			out.temp += p.temp
			temps++
		}
	}
	if count == 0 {
		out.temp = float32(math.NaN())
		return out
	}
	c := float32(count)
	out.cpu, out.memUsed, out.memCached, out.memAvail, out.swap = round1(out.cpu/c), round0(out.memUsed/c), round0(out.memCached/c), round0(out.memAvail/c), round0(out.swap/c)
	out.rx, out.tx, out.rxAll, out.txAll = round0(out.rx/c), round0(out.tx/c), round0(out.rxAll/c), round0(out.txAll/c)
	for j := range out.load {
		out.load[j] = round2(out.load[j] / c)
	}
	if temps > 0 {
		out.temp = round1(out.temp / float32(temps))
	} else {
		out.temp = float32(math.NaN())
	}
	return out
}

// Static returns the static facts.
func (s *Sampler) Static() Static {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.static
	out.Disks = append([]Disk{}, s.static.Disks...)
	return out
}

// Current returns the latest sample, or nil before the first one.
func (s *Sampler) Current() *Current {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.have {
		return nil
	}
	out := s.current
	out.PerCore = append([]float32{}, s.current.PerCore...)
	out.Pools = append([]Pool{}, s.current.Pools...)
	if last := s.fine.points[(s.fine.next-1)%FineLen].temp; last == last {
		out.Temp = &last
	}
	if s.static.BootTime > 0 {
		out.Uptime = out.Time - s.static.BootTime
	}
	return &out
}

// Series returns the whole fine or coarse ring, oldest point first.
func (s *Sampler) Series(res string) *Series {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch res {
	case Coarse:
		return s.coarse.series(Coarse, Step(Coarse))
	case Long:
		return s.long.series(Long, Step(Long))
	case Hour:
		return s.hour.series(Hour, Step(Hour))
	}
	return s.fine.series(Fine, FineStep)
}

func round0(v float32) float32 { return float32(math.Round(float64(v))) }
func round1(v float32) float32 { return float32(math.Round(float64(v)*10) / 10) }
func round2(v float32) float32 { return float32(math.Round(float64(v)*100) / 100) }
