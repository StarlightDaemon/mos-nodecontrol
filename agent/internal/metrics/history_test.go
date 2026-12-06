package metrics

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// load is the made-up CPU counter of one test host.
type load struct{ busy, samples uint64 }

var loads = map[*host]*load{}

// run takes n ten-second samples with a CPU reading that changes each time.
func (h *host) run(s *Sampler, n int) {
	l := loads[h]
	if l == nil {
		l = &load{}
		loads[h] = l
		h.t.Cleanup(func() { delete(loads, h) })
	}
	for i := 0; i < n; i++ {
		l.busy += 10 + (l.samples*7)%80
		l.samples++
		h.cpu([2]uint64{l.busy, l.samples*100 - l.busy})
		h.step(s)
	}
}

func crcOf(b []byte) []byte {
	var out [4]byte
	binary.LittleEndian.PutUint32(out[:], crc32.ChecksumIEEE(b))
	return out[:]
}

func started(h *host) *Sampler {
	s := h.sampler(Options{})
	s.Refresh()
	s.r.prime()
	return s
}

// fill puts n synthetic points straight into a ring, ending at time end.
func fill(r *ring, n int, end int64, step time.Duration) {
	for i := n - 1; i >= 0; i-- {
		v := float32(i%90) + 1
		r.add(point{t: end - int64(i)*int64(step/time.Second), cpu: v, cpuMax: v + 5, load: [3]float32{1, 2, 3}, memUsed: 1000, memCached: 200, memAvail: 3000, swap: 4, rx: 5, tx: 6, rxAll: 7, txAll: 8, temp: float32(math.NaN())})
	}
}

func same(t *testing.T, what string, a, b *Series) {
	t.Helper()
	if !reflect.DeepEqual(a.T, b.T) {
		t.Fatalf("%s: times differ: %d and %d points", what, len(a.T), len(b.T))
	}
	for name, col := range a.Cols {
		for i := range col {
			x, y := col[i], b.Cols[name][i]
			if x != y && !(x != x && y != y) {
				t.Fatalf("%s: %s[%d] = %v, want %v", what, name, i, y, x)
			}
		}
	}
}

func TestLongerRingsAreFilledFromTheMinuteRing(t *testing.T) {
	h := newHost(t)
	h.write("sys/class/hwmon/hwmon0/name", "coretemp\n")
	h.write("sys/class/hwmon/hwmon0/temp1_input", "40000\n")
	s := started(h)
	h.run(s, CoarsePer*LongPer-1)
	if s.Series(Long).Len() != 0 {
		t.Fatal("a five-minute point before five minutes")
	}
	h.run(s, 1)
	minute, long := s.Series(Coarse), s.Series(Long)
	if long.Len() != 1 || long.Step != 300 || long.Res != Long || long.First != 1 || long.T[0] != minute.T[4] {
		t.Fatalf("five-minute ring: %+v", long)
	}
	var sum, peak float32
	for i := 0; i < 5; i++ {
		sum += minute.Cols["cpu"][i]
		peak = max(peak, minute.Cols["cpu_max"][i])
	}
	if got := long.Cols["cpu"][0]; math.Abs(float64(got-sum/5)) > 0.06 {
		t.Fatalf("five-minute CPU is %v, the average of the minutes is %v", got, sum/5)
	}
	if long.Cols["cpu_max"][0] != peak || peak <= long.Cols["cpu"][0] {
		t.Fatalf("five-minute peak is %v, want the highest reading %v", long.Cols["cpu_max"][0], peak)
	}
	if long.Cols["temp"][0] != 40 || long.Cols["mem_used"][0] != minute.Cols["mem_used"][0] || long.Cols["load1"][0] != 0.52 {
		t.Fatalf("five-minute values: %v", long.Cols)
	}
	h.run(s, CoarsePer*(HourPer-LongPer))
	hour := s.Series(Hour)
	if hour.Len() != 1 || hour.Step != 3600 || hour.Res != Hour || s.Series(Long).Len() != 12 {
		t.Fatalf("hourly ring: %d points, five-minute ring %d", hour.Len(), s.Series(Long).Len())
	}
	if hour.Cols["cpu_max"][0] < long.Cols["cpu_max"][0] {
		t.Fatal("the hourly peak lost a reading")
	}
	// The existing rings are what they were.
	if s.Series(Fine).Len() != FineLen || s.Series(Coarse).Len() != 60 {
		t.Fatalf("fine %d coarse %d", s.Series(Fine).Len(), s.Series(Coarse).Len())
	}
}

func TestLimitsAndValidationOfTheLongerResolutions(t *testing.T) {
	want := map[string][2]int{Fine: {FineLen, 10}, Coarse: {CoarseLen, 60}, Long: {LongLen, 300}, Hour: {HourLen, 3600}}
	for _, res := range Resolutions {
		if Limit(res) != want[res][0] || int(Step(res)/time.Second) != want[res][1] {
			t.Fatalf("%s: limit %d step %v", res, Limit(res), Step(res))
		}
		ok := Series{Res: res, First: 1, T: make([]int64, Limit(res)), Cols: map[string]Column{"cpu": make(Column, Limit(res))}}
		if !ok.Valid() {
			t.Fatalf("%s: a full ring is refused", res)
		}
		ok.T = append(ok.T, 1)
		ok.Cols["cpu"] = append(ok.Cols["cpu"], 1)
		if ok.Valid() {
			t.Fatalf("%s: more points than the ring holds are accepted", res)
		}
	}
	if Limit("1d") != 0 || (&Series{Res: "1d"}).Valid() {
		t.Fatal("an unknown resolution is accepted")
	}
	if LongLen*300 != 7*86400 || HourLen*3600 != 90*86400 {
		t.Fatal("the rings do not cover 7 and 90 days")
	}
}

func TestHistorySurvivesARestart(t *testing.T) {
	h := newHost(t)
	dir := testutil.TempDir(t)
	a := started(h)
	h.run(a, CoarsePer*130) // 130 minutes
	size, err := a.SaveHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, HistoryFile))
	if err != nil || info.Size() != int64(size) || info.Mode().Perm() != 0o600 {
		t.Fatalf("saved file: %v %v", info, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("a temporary file was left behind: %v", entries)
	}

	// The server is off for three minutes and starts again.
	h.now = h.now.Add(3 * time.Minute)
	b := started(h)
	epoch, since := b.Epoch(), b.Since()
	h.run(b, CoarsePer*2)
	n, err := b.LoadHistory(dir)
	if err != nil || n != 130+26+2 {
		t.Fatalf("restored %d points: %v", n, err)
	}
	if b.Epoch() == epoch || b.Since() >= since || b.Since() != a.Series(Hour).T[0] && b.Since() != a.Series(Coarse).T[0] {
		t.Fatalf("epoch %q (was %q), history since %d (was %d)", b.Epoch(), epoch, b.Since(), since)
	}
	for _, res := range []string{Long, Hour} {
		same(t, res, a.Series(res), b.Series(res))
	}
	old, now := a.Series(Coarse), b.Series(Coarse)
	if now.Len() != 132 || now.First != 1 || now.Last() != 132 {
		t.Fatalf("minute ring after restore: %d points from %d", now.Len(), now.First)
	}
	for i := 0; i < old.Len(); i++ {
		if now.T[i] != old.T[i] || now.Cols["cpu"][i] != old.Cols["cpu"][i] || now.Cols["cpu_max"][i] != old.Cols["cpu_max"][i] {
			t.Fatal("restored minute point differs at", i)
		}
	}
	if gap := now.T[130] - now.T[129]; gap < 180 {
		t.Fatalf("the time the server was off is not a gap: %d s", gap)
	}
	for i := 1; i < now.Len(); i++ {
		if now.T[i] <= now.T[i-1] {
			t.Fatal("points out of order at", i)
		}
	}
	if b.Series(Fine).Len() != CoarsePer*2 {
		t.Fatal("the ten-second ring was touched")
	}
	// New points follow the restored ones, and the next five-minute point
	// does not average across the time the server was off.
	h.run(b, CoarsePer*3)
	now = b.Series(Coarse)
	if now.Len() != 135 || now.Last() != 135 {
		t.Fatalf("after restore the ring does not continue: %d", now.Len())
	}
	long := b.Series(Long)
	if long.Len() != 27 || long.T[26] != now.T[134] {
		t.Fatalf("five-minute ring after restore: %d points", long.Len())
	}
	var sum float32
	for i := 130; i < 135; i++ {
		sum += now.Cols["cpu"][i]
	}
	if got := long.Cols["cpu"][26]; math.Abs(float64(got-sum/5)) > 0.06 {
		t.Fatalf("the first five-minute point after the restart is %v, want %v from this run only", got, sum/5)
	}
	// A second save holds everything; a second load on a third run gives it back.
	if _, err := b.SaveHistory(dir); err != nil {
		t.Fatal(err)
	}
	c := started(h)
	if _, err := c.LoadHistory(dir); err != nil {
		t.Fatal(err)
	}
	same(t, "minute ring, third run", b.Series(Coarse), c.Series(Coarse))
}

func TestRestoreLeavesOutWhatIsTooOldOrInTheFuture(t *testing.T) {
	h := newHost(t)
	a := started(h)
	end := h.now.Unix()
	fill(&a.coarse, 100, end, Step(Coarse))
	fill(&a.long, 100, end, Step(Long))
	fill(&a.hour, 100, end, Step(Hour))
	data := a.Snapshot()

	// Two days later: the minute ring (24 hours) is gone, the others stay.
	h.now = h.now.Add(48 * time.Hour)
	b := started(h)
	if n, err := b.Restore(data); err != nil || n != 200 {
		t.Fatalf("after two days: %d, %v", n, err)
	}
	if b.Series(Coarse).Len() != 0 || b.Series(Long).Len() != 100 || b.Series(Hour).Len() != 100 {
		t.Fatal("wrong rings kept")
	}
	// Eight days after the save: the five-minute ring (7 days) is gone and
	// all 100 hourly points are still inside their 90 days.
	h.now = h.now.Add(6 * 24 * time.Hour)
	c := started(h)
	if n, _ := c.Restore(data); n != 100 || c.Series(Long).Len() != 0 {
		t.Fatalf("after eight days: %d", n)
	}
	// 92 days after the save every hourly point is older than 90 days.
	h.now = time.Unix(end, 0).Add(92 * 24 * time.Hour)
	d := started(h)
	if n, _ := d.Restore(data); n != 0 || d.Series(Hour).Len() != 0 {
		t.Fatalf("after 92 days: %d points", n)
	}
	// 30 hours before the newest point leaves the window: the window starts
	// at end-30h, so the hourly points from end-30h to end stay (the rule
	// is p.t >= now - 2160 h) and the older ones go.
	h.now = time.Unix(end, 0).Add(90*24*time.Hour - 30*time.Hour)
	pe := started(h)
	window := h.now.Unix() - int64(HourLen)*3600
	want := 0
	for i := 0; i < 100; i++ {
		if end-int64(i)*3600 >= window {
			want++
		}
	}
	if want != 31 {
		t.Fatalf("test arithmetic: %d hourly points expected inside the window", want)
	}
	if n, err := pe.Restore(data); err != nil || n != want {
		t.Fatalf("partial expiry: %d points, %v, want %d", n, err, want)
	}
	if hs := pe.Series(Hour); hs.Len() != want || hs.T[0] < window || hs.T[hs.Len()-1] != end {
		t.Fatalf("partial expiry: hourly ring %d points, first %d, window starts %d", hs.Len(), hs.T[0], window)
	}
	// A clock set back: nothing from the future is shown, and nothing breaks.
	h.now = time.Unix(end, 0).Add(-30 * time.Minute)
	e := started(h)
	n, err := e.Restore(data)
	if err != nil || n == 0 {
		t.Fatal(n, err)
	}
	for _, res := range savedRes {
		if s := e.Series(res); s.Len() > 0 && s.T[s.Len()-1] > h.now.Unix() {
			t.Fatalf("%s: a point from the future was restored", res)
		}
	}
	// Points that overlap what this run already has are not taken twice.
	h.now = time.Unix(end, 0)
	f := started(h)
	fill(&f.coarse, 10, end, Step(Coarse))
	if _, err := f.Restore(data); err != nil {
		t.Fatal(err)
	}
	if s := f.Series(Coarse); s.Len() != 100 {
		t.Fatalf("overlap: %d points, want 100", s.Len())
	}
	// A full ring takes nothing more.
	g := started(h)
	fill(&g.coarse, CoarseLen, end+int64(CoarseLen)*60, Step(Coarse))
	before := g.Epoch()
	fill(&g.long, LongLen, end+int64(LongLen)*300, Step(Long))
	fill(&g.hour, HourLen, end+int64(HourLen)*3600, Step(Hour))
	h.now = time.Unix(end+int64(HourLen)*3600, 0)
	if n, _ := g.Restore(data); n != 0 || g.Epoch() != before {
		t.Fatalf("a full ring took %d points", n)
	}
}

func TestDamagedHistoryIsDiscarded(t *testing.T) {
	h := newHost(t)
	a := started(h)
	fill(&a.coarse, 50, h.now.Unix(), Step(Coarse))
	fill(&a.long, 20, h.now.Unix(), Step(Long))
	good := a.Snapshot()
	sum := func(b []byte) []byte { // a valid checksum over changed content
		out := append([]byte(nil), b[:len(b)-4]...)
		return append(out, crcOf(out)...)
	}
	flipped := append([]byte(nil), good...)
	flipped[len(flipped)/2] ^= 0x40
	backwards := append([]byte(nil), good...)
	copy(backwards[len(historyMagic)+8+4:], backwards[len(historyMagic)+8+4+pointSize:len(historyMagic)+8+4+2*pointSize])
	negative := append([]byte(nil), good...)
	copy(negative[len(historyMagic)+8+4+8:], []byte{0, 0, 0x80, 0xbf}) // cpu = -1
	infinite := append([]byte(nil), good...)
	copy(infinite[len(historyMagic)+8+4+8:], []byte{0, 0, 0x80, 0x7f}) // cpu = +Inf
	tooMany := append([]byte(nil), good...)
	copy(tooMany[len(historyMagic)+8:], []byte{0xff, 0xff, 0xff, 0x7f})
	cases := map[string][]byte{
		"empty":                 {},
		"only the magic":        historyMagic,
		"another file":          []byte("{\"version\":1}\n"),
		"cut short":             good[:len(good)-100],
		"one byte changed":      flipped,
		"extra bytes":           sum(append(append([]byte(nil), good[:len(good)-4]...), 1, 2, 3, 4, 5, 6, 7, 8)),
		"times not rising":      sum(backwards),
		"a negative reading":    sum(negative),
		"an infinite reading":   sum(infinite),
		"more points than fit":  sum(tooMany),
		"another format number": sum(bytes.Replace(good, []byte("HISTORY-1"), []byte("HISTORY-2"), 1)),
	}
	for name, data := range cases {
		dir := testutil.TempDir(t)
		path := filepath.Join(dir, HistoryFile)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		b := started(h)
		h.run(b, CoarsePer)
		epoch, before := b.Epoch(), b.Series(Coarse)
		n, err := b.LoadHistory(dir)
		if !errors.Is(err, ErrDamaged) || n != 0 {
			t.Fatalf("%s: %d points, %v", name, n, err)
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("%s: the damaged file was kept", name)
		}
		if b.Epoch() != epoch || b.Series(Coarse).Len() != before.Len() || b.Series(Long).Len() != 0 {
			t.Fatalf("%s: the sampler was changed", name)
		}
		// The next save and load work.
		if _, err := b.SaveHistory(dir); err != nil {
			t.Fatal(name, err)
		}
		if _, err := started(h).LoadHistory(dir); err != nil {
			t.Fatal(name, err)
		}
	}
	// The good file itself loads.
	if n, err := started(h).Restore(good); err != nil || n != 70 {
		t.Fatal(n, err)
	}

	// No file: nothing to do. Something that is not a plain file, or far
	// too large: discarded without being read.
	dir := testutil.TempDir(t)
	if n, err := started(h).LoadHistory(dir); n != 0 || err != nil {
		t.Fatal("a missing file is an error:", err)
	}
	secret := filepath.Join(testutil.TempDir(t), "elsewhere")
	if err := os.WriteFile(secret, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, HistoryFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := started(h).LoadHistory(dir); !errors.Is(err, ErrDamaged) {
		t.Fatal("a link was followed:", err)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatal("the link's target was removed")
	}
	if err := os.WriteFile(filepath.Join(dir, HistoryFile), make([]byte, 1<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := started(h).LoadHistory(dir); !errors.Is(err, ErrDamaged) {
		t.Fatal("an oversized file was read:", err)
	}
}

// An unknown temperature (no sensor) stays unknown through a save.
func TestUnknownTemperatureIsKept(t *testing.T) {
	h := newHost(t)
	a := started(h)
	h.run(a, CoarsePer*5)
	b := started(h)
	if _, err := b.Restore(a.Snapshot()); err != nil {
		t.Fatal(err)
	}
	if v := b.Series(Long).Cols["temp"][0]; v == v {
		t.Fatalf("temperature became %v", v)
	}
}

// A save with every ring full: the size of the file and the time it takes.
// These are the figures in docs/DEVELOPMENT.md.
func TestSaveCost(t *testing.T) {
	h := newHost(t)
	s := started(h)
	end := h.now.Unix()
	fill(&s.coarse, CoarseLen, end, Step(Coarse))
	fill(&s.long, LongLen, end, Step(Long))
	fill(&s.hour, HourLen, end, Step(Hour))
	dir := testutil.TempDir(t)
	begin := time.Now()
	size, err := s.SaveHistory(dir)
	took := time.Since(begin)
	if err != nil {
		t.Fatal(err)
	}
	want := len(historyMagic) + 8 + 3*4 + (CoarseLen+LongLen+HourLen)*pointSize + 4
	if size != want || size > 400<<10 {
		t.Fatalf("a full save is %d bytes, want %d and under 400 KB", size, want)
	}
	begin = time.Now()
	b := started(h)
	n, err := b.LoadHistory(dir)
	if err != nil || n != CoarseLen+LongLen+HourLen {
		t.Fatal(n, err)
	}
	t.Logf("full save: %d bytes in %v (with fsync); load in %v", size, took.Round(10*time.Microsecond), time.Since(begin).Round(10*time.Microsecond))
}
