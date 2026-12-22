package metrics

import (
	"bufio"
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
func join(root, rel string) string        { return filepath.Join(root, rel) }

func statfs(path string) (total, available uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	size := uint64(st.Bsize)
	return st.Blocks * size, st.Bavail * size, nil
}

// statfsReserved returns the free space only root may use.
func statfsReserved(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	if st.Bfree < st.Bavail {
		return 0, nil
	}
	return (st.Bfree - st.Bavail) * uint64(st.Bsize), nil
}

// source is one kernel file kept open and re-read from its start. /proc and
// /sys files produce fresh content on every read at offset zero, so the
// ten-second sample needs no open, no close and no allocation.
type source struct {
	path string
	fd   int
	buf  []byte
}

func newSource(path string, size int) source {
	return source{path: path, fd: -1, buf: make([]byte, size)}
}

// read returns the file's content, or nil when it cannot be read. more says
// whether a full buffer should be treated as cut short and grown.
func (s *source) read(more func([]byte) bool) []byte {
	if s.path == "" {
		return nil
	}
	for {
		if s.fd < 0 {
			fd, err := syscall.Open(s.path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
			if err != nil {
				return nil
			}
			s.fd = fd
		}
		n, err := syscall.Pread(s.fd, s.buf, 0)
		if err != nil || n < 0 {
			s.close()
			return nil
		}
		if n == len(s.buf) && len(s.buf) < 1<<20 && (more == nil || more(s.buf)) {
			s.buf = make([]byte, 2*len(s.buf))
			continue
		}
		return s.buf[:n]
	}
}

func (s *source) close() {
	if s.fd >= 0 {
		_ = syscall.Close(s.fd)
		s.fd = -1
	}
}

type cpuTimes struct{ busy, steal, total uint64 }

// sample is one reading: the ring point plus the byte values the current
// view shows.
type sample struct {
	point
	memTotal, memUsedB, memCachedB, memAvailB uint64
	swapTotal, swapUsedB                      uint64
}

// reader does the reading and parsing. Only the sampling goroutine uses it.
type reader struct {
	opts                               Options
	stat, loadavg, meminfo, netdev, tz source
	slow                               int

	prevAll   cpuTimes
	prevCore  []cpuTimes
	perCore   []float32
	steal     float32 // share of the last interval stolen by the host, in percent
	prevTime  time.Time
	primed    bool
	primary   string
	physical  map[string]bool
	prevNet   [4]uint64 // rx, tx of the primary interface; rx, tx of all physical ones
	tempScale float32
}

func (r *reader) init(opts Options) {
	r.opts = opts
	r.stat = newSource(join(opts.Root, "proc/stat"), 8<<10)
	r.loadavg = newSource(join(opts.Root, "proc/loadavg"), 128)
	r.meminfo = newSource(join(opts.Root, "proc/meminfo"), 4<<10)
	r.netdev = newSource(join(opts.Root, "proc/net/dev"), 4<<10)
	r.tz = newSource("", 64)
	r.physical = map[string]bool{}
}

func (r *reader) close() {
	for _, s := range []*source{&r.stat, &r.loadavg, &r.meminfo, &r.netdev, &r.tz} {
		s.close()
	}
}

// prime takes the first CPU and network reading, which later ones are
// compared with.
func (r *reader) prime() { r.read(r.opts.Now()) }

// field returns the next space-separated field of line and the rest.
func field(line []byte) (word, rest []byte) {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	j := i
	for j < len(line) && line[j] != ' ' && line[j] != '\t' {
		j++
	}
	return line[i:j], line[j:]
}

func number(word []byte) (uint64, bool) {
	if len(word) == 0 || len(word) > 19 {
		return 0, false
	}
	var n uint64
	for _, c := range word {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + uint64(c-'0')
	}
	return n, true
}

func nextLine(b []byte) (line, rest []byte) {
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		return b[:i], b[i+1:]
	}
	return b, nil
}

func percent(now, before cpuTimes) float32 {
	if now.total <= before.total || now.busy < before.busy {
		return 0
	}
	return round1(float32(100 * float64(now.busy-before.busy) / float64(now.total-before.total)))
}

// stolen is the share of the interval a virtual machine spent waiting for its
// host. It is part of busy as well (see cpuLine).
func stolen(now, before cpuTimes) float32 {
	if now.total <= before.total || now.steal < before.steal {
		return 0
	}
	return round1(float32(100 * float64(now.steal-before.steal) / float64(now.total-before.total)))
}

// cpuLine parses "cpu[N] user nice system idle iowait irq softirq steal ...".
// Busy is everything but idle and iowait; guest time is already inside user.
// Steal stays inside busy, as it always was, so charts and older servers keep
// meaning the same thing; it is also kept on its own (OL-039).
func cpuLine(rest []byte) (cpuTimes, bool) {
	var t cpuTimes
	var word []byte
	for i := 0; i < 8; i++ {
		word, rest = field(rest)
		n, ok := number(word)
		if !ok {
			if i < 4 {
				return t, false
			}
			break // old kernels have fewer columns
		}
		t.total += n
		if i != 3 && i != 4 {
			t.busy += n
		}
		if i == 7 {
			t.steal = n
		}
	}
	return t, true
}

func (r *reader) cpu() (float32, bool) {
	// The cpu lines come first. A full buffer whose last line is still a
	// cpu line means there are more cores than fit.
	data := r.stat.read(func(b []byte) bool {
		i := bytes.LastIndexByte(b[:len(b)-1], '\n')
		return bytes.HasPrefix(b[i+1:], []byte("cpu"))
	})
	if data == nil {
		return 0, false
	}
	var all float32
	seen, found := 0, false
	for len(data) > 0 {
		var line []byte
		line, data = nextLine(data)
		if !bytes.HasPrefix(line, []byte("cpu")) {
			break
		}
		name, rest := field(line)
		t, ok := cpuLine(rest)
		if !ok {
			continue
		}
		if len(name) == 3 {
			all, found = percent(t, r.prevAll), true
			r.steal = stolen(t, r.prevAll)
			r.prevAll = t
			continue
		}
		// Cores are listed in order; an offline core is simply missing.
		if seen == len(r.prevCore) {
			r.prevCore = append(r.prevCore, cpuTimes{})
			r.perCore = append(r.perCore, 0)
		}
		r.perCore[seen] = percent(t, r.prevCore[seen])
		r.prevCore[seen] = t
		seen++
	}
	r.prevCore, r.perCore = r.prevCore[:seen], r.perCore[:seen]
	return all, found
}

func (r *reader) load() (out [3]float32) {
	data := r.loadavg.read(nil)
	for i := range out {
		var word []byte
		word, data = field(data)
		// "0.52": parse without converting to a string.
		whole, frac, scale, dot := uint64(0), uint64(0), float32(1), false
		for _, c := range word {
			switch {
			case c == '.' && !dot:
				dot = true
			case c >= '0' && c <= '9' && !dot && whole < 1e9:
				whole = whole*10 + uint64(c-'0')
			case c >= '0' && c <= '9' && scale < 1e4:
				frac, scale = frac*10+uint64(c-'0'), scale*10
			default:
			}
		}
		out[i] = round2(float32(whole) + float32(frac)/scale)
	}
	return out
}

func (r *reader) memory(s *sample) {
	data := r.meminfo.read(nil)
	var free, buffers, cached, reclaim, swapFree uint64
	haveAvail := false
	for len(data) > 0 {
		var line []byte
		line, data = nextLine(data)
		name, rest := field(line)
		word, _ := field(rest)
		n, ok := number(word)
		if !ok {
			continue
		}
		n *= 1024
		switch string(name) { // the compiler compares without allocating
		case "MemTotal:":
			s.memTotal = n
		case "MemFree:":
			free = n
		case "MemAvailable:":
			s.memAvailB, haveAvail = n, true
		case "Buffers:":
			buffers = n
		case "Cached:":
			cached = n
		case "SReclaimable:":
			reclaim = n
		case "SwapTotal:":
			s.swapTotal = n
		case "SwapFree:":
			swapFree = n
		}
	}
	s.memCachedB = buffers + cached + reclaim
	if !haveAvail {
		s.memAvailB = free + s.memCachedB
	}
	s.memAvailB = min(s.memAvailB, s.memTotal)
	// Used is what programs hold: total minus what the kernel could hand out.
	s.memUsedB = s.memTotal - s.memAvailB
	s.memCachedB = min(s.memCachedB, s.memTotal)
	if s.swapTotal >= swapFree {
		s.swapUsedB = s.swapTotal - swapFree
	}
	const mib = 1 << 20
	s.memUsed, s.memCached, s.memAvail, s.swap = float32(s.memUsedB/mib), float32(s.memCachedB/mib), float32(s.memAvailB/mib), float32(s.swapUsedB/mib)
}

// network returns byte counters: the primary interface's and the sum over
// physical interfaces.
func (r *reader) network() (out [4]uint64) {
	data := r.netdev.read(nil)
	for len(data) > 0 {
		var line []byte
		line, data = nextLine(data)
		colon := bytes.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		name := bytes.TrimLeft(line[:colon], " ")
		isPrimary, isPhysical := string(name) == r.primary && r.primary != "", r.physical[string(name)]
		if !isPrimary && !isPhysical {
			continue
		}
		rest := line[colon+1:]
		var rx, tx uint64
		for i := 0; i < 9; i++ {
			var word []byte
			word, rest = field(rest)
			n, _ := number(word)
			if i == 0 {
				rx = n
			} else if i == 8 {
				tx = n
			}
		}
		if isPrimary {
			out[0], out[1] = rx, tx
		}
		if isPhysical {
			out[2], out[3] = out[2]+rx, out[3]+tx
		}
	}
	return out
}

func (r *reader) temperature() float32 {
	data := r.tz.read(nil)
	word, _ := field(bytes.TrimRight(data, "\n"))
	n, ok := number(word)
	if !ok || n == 0 || n > 200000 {
		return float32(math.NaN())
	}
	return round1(float32(n) / 1000)
}

// read takes one reading. It reports false until two readings exist, because
// CPU use and network rates are differences.
func (r *reader) read(now time.Time) (sample, bool) {
	var s sample
	s.t = now.Unix()
	cpu, ok := r.cpu()
	if !ok {
		return s, false
	}
	s.cpu = cpu
	s.load = r.load()
	r.memory(&s)
	net := r.network()
	elapsed := float32(now.Sub(r.prevTime).Seconds())
	if r.primed && elapsed > 0 {
		rate := func(i int) float32 {
			if net[i] < r.prevNet[i] { // counter restarted
				return 0
			}
			return round0(float32(net[i]-r.prevNet[i]) / elapsed)
		}
		s.rx, s.tx, s.rxAll, s.txAll = rate(0), rate(1), rate(2), rate(3)
	}
	s.temp = r.temperature()
	primed := r.primed && elapsed > 0
	r.prevNet, r.prevTime, r.primed = net, now, true
	return s, primed
}

// interfaces refreshes which interface is the primary one and which are
// physical: those with a device behind them, minus container and tunnel
// interfaces.
func (r *reader) interfaces() {
	primary := ""
	if r.opts.Primary != nil {
		primary = r.opts.Primary()
	}
	physical := map[string]bool{}
	entries, _ := os.ReadDir(join(r.opts.Root, "sys/class/net"))
	for _, e := range entries {
		name := e.Name()
		if name == "lo" || (r.opts.Virtual != nil && r.opts.Virtual(name)) {
			continue
		}
		if _, err := os.Stat(join(r.opts.Root, "sys/class/net/"+name+"/device")); err == nil {
			physical[name] = true
		}
	}
	if primary != r.primary {
		r.prevNet[0], r.prevNet[1] = 0, 0 // the next rate for the primary interface reads zero, not a jump
	}
	r.primary, r.physical = primary, physical
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// findTemp picks the CPU temperature sensor: AMD k10temp or zenpower, Intel
// coretemp, else the x86 package thermal zone. No sensor is not an error.
func (r *reader) findTemp() {
	if r.tz.path != "" {
		if _, err := os.Stat(r.tz.path); err == nil {
			return
		}
		r.tz.close()
		r.tz.path = ""
	}
	hwmons, _ := filepath.Glob(join(r.opts.Root, "sys/class/hwmon/hwmon*"))
	sort.Strings(hwmons)
	labelled := func(dir string, want ...string) string {
		labels, _ := filepath.Glob(filepath.Join(dir, "temp*_label"))
		sort.Strings(labels)
		for _, w := range want {
			for _, l := range labels {
				if strings.HasPrefix(readTrim(l), w) {
					return strings.TrimSuffix(l, "_label") + "_input"
				}
			}
		}
		return filepath.Join(dir, "temp1_input")
	}
	found := ""
	for _, dir := range hwmons {
		switch readTrim(filepath.Join(dir, "name")) {
		case "k10temp", "zenpower":
			found = labelled(dir, "Tdie", "Tctl")
		case "coretemp":
			found = labelled(dir, "Package id")
		default:
			continue
		}
		if _, err := os.Stat(found); err == nil {
			break
		}
		found = ""
	}
	if found == "" {
		zones, _ := filepath.Glob(join(r.opts.Root, "sys/class/thermal/thermal_zone*"))
		sort.Strings(zones)
		for _, dir := range zones {
			if readTrim(filepath.Join(dir, "type")) == "x86_pkg_temp" {
				found = filepath.Join(dir, "temp")
				break
			}
		}
	}
	r.tz.path = found
}

// Filesystems that are not pools: kernel and memory filesystems, container
// layers, and network shares (a dead share would block the sampler).
var notPools = map[string]bool{"tmpfs": true, "overlay": true, "devtmpfs": true, "ramfs": true, "proc": true, "sysfs": true, "squashfs": true, "autofs": true,
	"nfs": true, "nfs4": true, "cifs": true, "smb3": true, "fuse.sshfs": true, "9p": true}

// pools lists the plugin's own pool and every filesystem mounted directly
// under /mnt (MOS mounts a pool at /mnt/<name>). Only the name leaves here.
func (r *reader) pools() []Pool {
	out := []Pool{}
	seen := map[string]bool{}
	add := func(name, path string) {
		if name == "" || seen[name] || len(out) >= 32 {
			return
		}
		total, avail, err := r.opts.Statfs(path)
		if err != nil || total == 0 {
			return
		}
		var reserved uint64
		if r.opts.Reserved != nil {
			// A failed or senseless reading counts as no reserve: the pool is
			// then shown a little fuller than it is, never emptier.
			if v, err := r.opts.Reserved(path); err == nil && v <= total && avail <= total-v {
				reserved = v
			}
		}
		seen[name] = true
		out = append(out, Pool{Name: clean(name, 64), Total: total, Available: avail, Reserved: reserved})
	}
	known := ""
	if r.opts.KnownPool != nil {
		name, path := r.opts.KnownPool()
		known = path
		if name != "" && path != "" && mounted(r.opts.MountInfo, path) {
			add(name, path)
		}
	}
	f, err := os.Open(r.opts.MountInfo)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		point, fstype := mountLine(sc.Text())
		if point == known || notPools[fstype] || !strings.HasPrefix(point, "/mnt/") || strings.Contains(point[5:], "/") || len(point) == 5 {
			continue
		}
		add(point[5:], join(r.opts.Root, point))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// mountLine returns the mount point and filesystem type of one mountinfo line.
func mountLine(line string) (point, fstype string) {
	fields := mos.MountInfoFields(line)
	if len(fields) < 7 {
		return "", ""
	}
	for i := 6; i < len(fields)-1; i++ {
		if fields[i] == "-" {
			return unescape(fields[4]), fields[i+1]
		}
	}
	return "", ""
}

// unescape undoes mountinfo's octal escapes (\040 for a space).
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func mounted(mountinfo, path string) bool {
	f, err := os.Open(mountinfo)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if point, _ := mountLine(sc.Text()); point == path {
			return true
		}
	}
	return false
}

// clean keeps letters, digits and a few plain separators, so a name read
// from hardware or from another server can never carry a path or markup.
func clean(s string, limit int) string {
	var b strings.Builder
	for _, c := range s {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(" ._-+()@", c)
		if ok && b.Len() < limit {
			b.WriteRune(c)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

var skipDisks = []string{"loop", "ram", "zram", "dm-", "md", "nbd", "sr", "fd"}

func (r *reader) static() Static {
	st := Static{Arch: runtime.GOARCH, Disks: []Disk{}}
	st.Kernel = clean(readTrim(join(r.opts.Root, "proc/sys/kernel/osrelease")), 64)

	sockets, cores := map[string]bool{}, map[string]bool{}
	physical := ""
	if f, err := os.Open(join(r.opts.Root, "proc/cpuinfo")); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			key, value, ok := strings.Cut(sc.Text(), ":")
			if !ok {
				continue
			}
			key, value = strings.TrimSpace(key), strings.TrimSpace(value)
			switch key {
			case "processor":
				st.Threads++
			case "model name":
				if st.CPUModel == "" {
					st.CPUModel = clean(value, 96)
				}
			case "physical id":
				physical = value
				sockets[value] = true
			case "core id":
				cores[physical+"/"+value] = true
			}
		}
		f.Close()
	}
	st.Sockets, st.Cores = len(sockets), len(cores)
	if st.Threads == 0 {
		st.Threads = runtime.NumCPU()
	}

	var s sample
	r.memory(&s)
	st.MemoryTotal, st.SwapTotal = s.memTotal, s.swapTotal

	if up, _, ok := strings.Cut(readTrim(join(r.opts.Root, "proc/uptime")), " "); ok {
		if seconds, err := strconv.ParseFloat(up, 64); err == nil && seconds >= 0 {
			st.BootTime = r.opts.Now().Unix() - int64(seconds)
		}
	}

	entries, _ := os.ReadDir(join(r.opts.Root, "sys/block"))
disks:
	for _, e := range entries {
		name := e.Name()
		for _, prefix := range skipDisks {
			if strings.HasPrefix(name, prefix) {
				continue disks
			}
		}
		dir := join(r.opts.Root, "sys/block/"+name)
		sectors, err := strconv.ParseUint(readTrim(filepath.Join(dir, "size")), 10, 64)
		if err != nil || sectors == 0 || len(st.Disks) >= 64 {
			continue
		}
		kind := "ssd"
		if strings.HasPrefix(name, "nvme") {
			kind = "nvme"
		} else if readTrim(filepath.Join(dir, "queue/rotational")) == "1" {
			kind = "hdd"
		}
		st.Disks = append(st.Disks, Disk{Name: clean(name, 32), Size: sectors * 512, Kind: kind, Model: clean(readTrim(filepath.Join(dir, "device/model")), 64)})
	}
	sort.Slice(st.Disks, func(i, j int) bool { return st.Disks[i].Name < st.Disks[j].Name })
	return st
}

// Clean bounds and scrubs facts received from another server before they are
// cached or shown.
func (st *Static) Clean() {
	st.Kernel, st.Arch, st.CPUModel = clean(st.Kernel, 64), clean(st.Arch, 16), clean(st.CPUModel, 96)
	st.Sockets, st.Cores, st.Threads = clamp(st.Sockets), clamp(st.Cores), clamp(st.Threads)
	if len(st.Disks) > 64 {
		st.Disks = st.Disks[:64]
	}
	for i := range st.Disks {
		d := &st.Disks[i]
		d.Name, d.Model = clean(d.Name, 32), clean(d.Model, 64)
		if d.Kind != "hdd" && d.Kind != "ssd" && d.Kind != "nvme" {
			d.Kind = ""
		}
	}
}

// Clean does the same for a current sample.
func (c *Current) Clean() {
	if f := float64(c.CPUSteal); math.IsNaN(f) || f < 0 {
		c.CPUSteal = 0
	} else if f > 100 {
		c.CPUSteal = 100
	}
	if len(c.PerCore) > 1024 {
		c.PerCore = c.PerCore[:1024]
	}
	if len(c.Pools) > 32 {
		c.Pools = c.Pools[:32]
	}
	for i := range c.Pools {
		c.Pools[i].Name = clean(c.Pools[i].Name, 64)
		// A reserve that does not fit beside the available space is dropped,
		// as the local reader does: the pool then reads fuller, never emptier.
		if p := c.Pools[i]; p.Reserved > p.Total || p.Available > p.Total-p.Reserved {
			c.Pools[i].Reserved = 0
		}
	}
}

func clamp(n int) int { return max(0, min(n, 4096)) }
