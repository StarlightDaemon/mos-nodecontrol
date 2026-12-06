package metrics

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"time"
)

// HistoryFile is the saved history in the state directory on the selected
// pool (D-031). It holds the one-minute, five-minute and hourly rings; the
// ten-second ring is never saved.
const HistoryFile = "metrics-history.bin"

// The file: the magic line, the time it was written (Unix seconds), then
// for each saved ring its number of points and the points, oldest first,
// and last a CRC-32 of everything before it. All numbers little-endian. A
// point is its time and fourteen 32-bit floats: 64 bytes.
var historyMagic = []byte("MOSNC-HISTORY-1\n")

const pointSize = 8 + 14*4

// ErrDamaged is returned for a history file that cannot be used.
var ErrDamaged = errors.New("the saved metrics history is damaged")

func (s *Sampler) saved() []*ring { return []*ring{&s.coarse, &s.long, &s.hour} }

var savedRes = []string{Coarse, Long, Hour}

func (p *point) put(b []byte) {
	binary.LittleEndian.PutUint64(b, uint64(p.t))
	for i, v := range p.values() {
		binary.LittleEndian.PutUint32(b[8+4*i:], math.Float32bits(v))
	}
}

func (p *point) values() [14]float32 {
	return [14]float32{p.cpu, p.cpuMax, p.load[0], p.load[1], p.load[2], p.memUsed, p.memCached, p.memAvail, p.swap, p.rx, p.tx, p.rxAll, p.txAll, p.temp}
}

// get reads one point and reports whether every value is a number that a
// sample can produce. Only the temperature may be unknown (NaN).
func (p *point) get(b []byte) bool {
	p.t = int64(binary.LittleEndian.Uint64(b))
	var v [14]float32
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[8+4*i:]))
		if math.IsInf(float64(v[i]), 0) || v[i] < 0 && i != 13 || (v[i] != v[i] && i != 13) {
			return false
		}
	}
	p.cpu, p.cpuMax, p.load = v[0], v[1], [3]float32{v[2], v[3], v[4]}
	p.memUsed, p.memCached, p.memAvail, p.swap = v[5], v[6], v[7], v[8]
	p.rx, p.tx, p.rxAll, p.txAll, p.temp = v[9], v[10], v[11], v[12], v[13]
	return true
}

// Snapshot returns the saved rings in the file format.
func (s *Sampler) Snapshot() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out bytes.Buffer
	out.Write(historyMagic)
	var word [8]byte
	binary.LittleEndian.PutUint64(word[:], uint64(s.opts.Now().Unix()))
	out.Write(word[:])
	var slot [pointSize]byte
	for _, r := range s.saved() {
		n := min(r.next, uint64(len(r.points)))
		binary.LittleEndian.PutUint32(word[:4], uint32(n))
		out.Write(word[:4])
		for i := r.next - n; i < r.next; i++ {
			r.points[i%uint64(len(r.points))].put(slot[:])
			out.Write(slot[:])
		}
	}
	binary.LittleEndian.PutUint32(word[:4], crc32.ChecksumIEEE(out.Bytes()))
	out.Write(word[:4])
	return out.Bytes()
}

// Restore puts saved history in front of what this run has sampled so far.
// Points too old for their ring, from the future, or not older than this
// run's own points are left out. It returns the number of points taken, or
// ErrDamaged when the data is not a history file; then nothing is changed.
func (s *Sampler) Restore(data []byte) (int, error) {
	if len(data) < len(historyMagic)+8+4 || !bytes.Equal(data[:len(historyMagic)], historyMagic) {
		return 0, ErrDamaged
	}
	body, sum := data[:len(data)-4], binary.LittleEndian.Uint32(data[len(data)-4:])
	if crc32.ChecksumIEEE(body) != sum {
		return 0, ErrDamaged
	}
	rest := body[len(historyMagic)+8:]
	now := s.opts.Now().Unix()
	var loaded [3][]point
	for i, res := range savedRes {
		if len(rest) < 4 {
			return 0, ErrDamaged
		}
		n := int(binary.LittleEndian.Uint32(rest))
		rest = rest[4:]
		if n > Limit(res) || len(rest) < n*pointSize {
			return 0, ErrDamaged
		}
		step := int64(Step(res) / time.Second)
		oldest := now - int64(Limit(res))*step
		var last int64
		for j := 0; j < n; j++ {
			var p point
			if !p.get(rest[j*pointSize:]) || p.t <= last {
				return 0, ErrDamaged
			}
			last = p.t
			// A clock that was wrong when the file was written must not
			// leave points in the future on the chart.
			if p.t >= oldest && p.t <= now {
				loaded[i] = append(loaded[i], p)
			}
		}
		rest = rest[n*pointSize:]
	}
	if len(rest) != 0 {
		return 0, ErrDamaged
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	taken := 0
	earliest := s.since
	for i, r := range s.saved() {
		size := uint64(len(r.points))
		n := min(r.next, size)
		live := make([]point, 0, n)
		for j := r.next - n; j < r.next; j++ {
			live = append(live, r.points[j%size])
		}
		old := loaded[i]
		if len(live) > 0 {
			for len(old) > 0 && old[len(old)-1].t >= live[0].t {
				old = old[:len(old)-1]
			}
		}
		if room := int(size) - len(live); len(old) > room {
			old = old[len(old)-room:]
		}
		if len(old) == 0 {
			continue
		}
		taken += len(old)
		earliest = min(earliest, old[0].t)
		// The run's own points keep their sequence numbers; the restored
		// ones take the numbers before them, so the ring starts over.
		all := append(old, live...)
		r.next = 0
		for _, p := range all {
			r.add(p)
		}
	}
	if taken > 0 {
		// Sequence numbers changed: every asker must fetch the rings again.
		s.epoch += "r"
		s.since = earliest
	}
	return taken, nil
}

// SaveHistory writes the saved rings to dir through a temporary file, so a
// crash or power loss leaves either the old file or the new one.
func (s *Sampler) SaveHistory(dir string) (int, error) {
	data := s.Snapshot()
	f, err := os.CreateTemp(dir, ".metrics-history-")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, err
	}
	return len(data), os.Rename(f.Name(), filepath.Join(dir, HistoryFile))
}

// LoadHistory restores the history saved in dir. A missing file is not an
// error. A damaged file is removed, so it is reported once, and ErrDamaged
// is returned.
func (s *Sampler) LoadHistory(dir string) (int, error) {
	path := filepath.Join(dir, HistoryFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	// The largest file the rings can produce is under 400 KB.
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		_ = os.Remove(path)
		return 0, ErrDamaged
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	n, err := s.Restore(data)
	if errors.Is(err, ErrDamaged) {
		_ = os.Remove(path)
	}
	return n, err
}
