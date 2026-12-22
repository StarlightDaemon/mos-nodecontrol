package hostprep

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"golang.org/x/sys/unix"
)

// A settled mount requires evidence independent of the MOS status code.
// The observer supplies a binding to this filesystem and the capacity
// measured on the held mount. Neither field is a reusable authorization.
type MountedPool struct {
	target string
	free   uint64
}

func (m *MountedPool) FreeMiB() uint64 { return m.free }

// MountTarget binds the approved registration and stable media identities.
// Kernel device numbers are checked during each observation. They are
// included in the preflight proof but may change across a reboot.
func MountTarget(r Request, d *Disk) string {
	if !r.Valid() || r.Operation != Mount || d == nil || r.Pool.Disk != d.Name || !d.registered(*r.Pool) || !d.validVolume() ||
		!d.Whole || !d.Fixed || !d.Writable || !d.Unique || !d.NoHolders || !validWWN(d.WWN) || d.poolMounts > 1 {
		return ""
	}
	var table, part string
	capacity := d.Bytes
	if p := d.Partition; p != nil {
		table, part, capacity = p.TableID, p.ID, p.Bytes
	}
	raw, err := json.Marshal(struct {
		Request                                          Request
		Disk, Table, Partition, Filesystem, Registration string
		Bytes, Capacity                                  uint64
	}{r, d.WWN, table, part, d.UUID, d.Registration, d.Bytes, capacity})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s Survey) observeMount(r Request, d *Disk) *MountedPool {
	target := MountTarget(r, d)
	if target == "" || d.Unmounted || !d.atPool {
		return nil
	}
	device := d.Device
	capacity := d.Bytes
	if d.Partition != nil {
		device = d.Partition.Device
		capacity = d.Partition.Bytes
	}
	inspect := s.mount
	if inspect == nil {
		if s.sys != "" || s.run != nil || s.registry != nil {
			return nil
		}
		inspect = mountedCapacity
	}
	free, err := inspect("/mnt/"+r.Pool.Name, device, d.UUID)
	if err != nil || free > capacity>>20 {
		return nil
	}
	return &MountedPool{target: target, free: free}
}

// Open only the pool root. Never create a marker, replay a journal,
// mount a filesystem or write to the device during a storage preview.
func mountedCapacity(path, device, volume string) (uint64, error) {
	if !validDevice(device) || !canonicalID(volume) {
		return 0, ErrSurvey
	}
	return poolCapacity("/proc/self/mountinfo", path, device, volume)
}

// PoolAvailableMiB measures the selected plugin pool for a capacity
// estimate only. It supplies neither a registered pool identity nor a
// MountedPool proof. A missing mount must never count free root space.
func PoolAvailableMiB(mounts, path string) (uint64, error) {
	if !filepath.IsAbs(mounts) || !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return 0, ErrSurvey
	}
	return poolCapacity(mounts, path, "", "")
}

func poolCapacity(mounts, path, device, volume string) (uint64, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return 0, ErrSurvey
	}
	root := os.NewFile(uintptr(fd), "selected pool root")
	defer root.Close()
	before, err := mos.PinnedPoolRecord(mounts, path, root)
	if err != nil || volume != "" && mos.MountedUUID(device) != volume {
		return 0, ErrSurvey
	}
	var fs unix.Statfs_t
	var st unix.Stat_t
	if unix.Fstatfs(fd, &fs) != nil || unix.Fstat(fd, &st) != nil {
		return 0, ErrSurvey
	}
	after, err := mos.PinnedPoolRecord(mounts, path, root)
	if err != nil || after != before || volume != "" && mos.MountedUUID(device) != volume {
		return 0, ErrSurvey
	}
	if device == "" {
		device = fmt.Sprintf("%d:%d", unix.Major(st.Dev), unix.Minor(st.Dev))
	}
	return measuredCapacity(after, device, st.Dev, fs)
}

func measuredCapacity(record, device string, dev uint64, fs unix.Statfs_t) (uint64, error) {
	fields := strings.Fields(record)
	if !validDevice(device) || len(fields) < 6 || fields[2] != device || fmt.Sprintf("%d:%d", unix.Major(dev), unix.Minor(dev)) != device ||
		fs.Type != unix.EXT4_SUPER_MAGIC || fs.Flags&unix.ST_RDONLY != 0 || fs.Bsize <= 0 ||
		fs.Blocks == 0 || fs.Bavail > fs.Bfree || fs.Bfree > fs.Blocks || fs.Blocks > math.MaxUint64/uint64(fs.Bsize) {
		return 0, ErrSurvey
	}
	return fs.Bavail * uint64(fs.Bsize) >> 20, nil
}
