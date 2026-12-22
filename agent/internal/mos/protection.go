package mos

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Protection describes only the mounted filesystem in this MOS instance.
// It says nothing about the hypervisor, file encryption, recovery keys or
// other copies. The observation is never authority to move a workload.
type Protection string

const (
	UnknownProtection Protection = "unknown"
	DirectDevice      Protection = "direct"
	ActiveLUKS2       Protection = "luks2"
)

type blockLayer struct {
	device, path          string
	mapper, uuid, sectors string
	direct                bool
}

var (
	directDisk = regexp.MustCompile(`^((sd|vd|xvd)[a-z]{1,3}|nvme[0-9]{1,3}n[1-9][0-9]{0,2})$`)
	dmDevice   = regexp.MustCompile(`^dm-(0|[1-9][0-9]{0,8})$`)
	mapperName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_+.-]{0,126}$`)
	mappingID  = regexp.MustCompile(`^CRYPT-LUKS2-([0-9a-f]{32})-(.+)$`)
)

func positive(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n != 0 && strconv.FormatUint(n, 10) == s
}

func (l blockLayer) luks() bool {
	m := mappingID.FindStringSubmatch(l.uuid)
	return len(m) == 3 && strings.Trim(m[1], "0") != "" && mapperName.MatchString(l.mapper) &&
		m[2] == l.mapper && positive(l.sectors) && dmDevice.MatchString(filepath.Base(l.path)) && !l.direct
}

func deviceNumber(dev uint64) string {
	return fmt.Sprintf("%d:%d", unix.Major(dev), unix.Minor(dev))
}

// Read only fixed kernel metadata. Never open a block device, key file,
// device-mapper table, or the MOS settings to decide encryption.
func kernelLayer(device string) blockLayer {
	if !mountDevice(device) || strings.HasPrefix(device, "0:") {
		return blockLayer{}
	}
	path, err := filepath.EvalSymlinks("/sys/dev/block/" + device)
	if err != nil || !strings.HasPrefix(path, "/sys/devices/") {
		return blockLayer{}
	}
	get := func(name string) string {
		b, e := os.ReadFile(filepath.Join(path, name))
		if e != nil || len(b) > 512 || !bytes.HasSuffix(b, []byte{'\n'}) {
			return ""
		}
		return string(b[:len(b)-1])
	}
	if get("dev") != device {
		return blockLayer{}
	}
	l := blockLayer{device: device, path: path, sectors: get("size")}
	if !positive(l.sectors) {
		return blockLayer{}
	}
	if dmDevice.MatchString(filepath.Base(path)) {
		l.mapper = get("dm/name")
		l.uuid = get("dm/uuid")
		if !l.luks() || get("dm/suspended") != "0" {
			return blockLayer{}
		}
		// Correlate the status lookup with the actual mapped block number.
		var st unix.Stat_t
		if unix.Stat("/dev/mapper/"+l.mapper, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFBLK || deviceNumber(st.Rdev) != device {
			return blockLayer{}
		}
		return l
	}
	// Limit the negative result to a simple disk or a partition on one.
	// A stack, loop device or missing kernel information stays unknown.
	disk := path
	if part := get("partition"); part != "" {
		disk = filepath.Dir(path)
		suffix := part
		if strings.HasPrefix(filepath.Base(disk), "nvme") {
			suffix = "p" + part
		}
		if !positive(part) || filepath.Base(path) != filepath.Base(disk)+suffix {
			return blockLayer{}
		}
	}
	if !directDisk.MatchString(filepath.Base(disk)) {
		return blockLayer{}
	}
	info, e := os.Stat(filepath.Join(disk, "device"))
	slaves, err := os.ReadDir(filepath.Join(disk, "slaves"))
	if err != nil || len(slaves) != 0 || e != nil || !info.IsDir() {
		return blockLayer{}
	}
	l.direct = true
	return l
}

type layerProbe struct {
	layer  func(string) blockLayer
	status func(context.Context, string, string) string
}

const (
	cryptStatus = "/usr/sbin/cryptsetup"
	mapStatus   = "/usr/sbin/dmsetup"
	statusLimit = 8192
)

func mappingStatus(ctx context.Context, tool, name string) string {
	if !mapperName.MatchString(name) || ctx.Err() != nil {
		return ""
	}
	args := []string{"status", name}
	switch tool {
	case mapStatus:
		args = []string{"status", "--noflush", name}
	case cryptStatus:
	default:
		return ""
	}
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=/nonexistent"}
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	var output smallStatus
	cmd.Stdout = &output
	if cmd.Run() != nil || ctx.Err() != nil {
		return ""
	}
	return output.buf.String()
}

type smallStatus struct{ buf bytes.Buffer }

func (s *smallStatus) Write(p []byte) (int, error) {
	if len(p) > statusLimit-s.buf.Len() {
		return 0, io.ErrShortBuffer
	}
	return s.buf.Write(p)
}

// Only recognize one full-length crypt target and an active LUKS2
// mapping with a known data cipher. Names or a configured flag alone
// cannot produce a positive result.
func (l blockLayer) active(dm, crypt string) bool {
	if !l.luks() || len(dm) > statusLimit || len(crypt) > statusLimit || strings.ContainsAny(dm+crypt, "\x00\r") {
		return false
	}
	if strings.Join(strings.Fields(dm), " ") != "0 "+l.sectors+" crypt" || strings.Contains(strings.TrimSpace(dm), "\n") {
		return false
	}
	first, rest, ok := strings.Cut(crypt, "\n")
	if !ok || first != "/dev/mapper/"+l.mapper+" is active and is in use." {
		return false
	}
	obs := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(rest, "\n"), "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), ":")
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if !found || value == "" || obs[key] != "" {
			return false
		}
		switch key {
		case "type", "cipher", "keysize", "size", "mode", "device", "sector size", "offset", "key location", "flags":
			obs[key] = value
		default:
			return false
		}
	}
	return obs["type"] == "LUKS2" && obs["cipher"] == "aes-xts-plain64" &&
		(obs["keysize"] == "512 bits" || obs["keysize"] == "256 bits") &&
		obs["size"] == l.sectors+" sectors" && obs["mode"] == "read/write"
}

func (p layerProbe) classify(ctx context.Context, device string) Protection {
	l := p.layer(device)
	if ctx.Err() != nil || !mountDevice(device) || l.device != device || !positive(l.sectors) {
		return UnknownProtection
	}
	if l.direct && l.uuid == "" && l.mapper == "" && p.layer(device) == l && ctx.Err() == nil {
		return DirectDevice
	}
	if !l.luks() {
		return UnknownProtection
	}
	before := p.status(ctx, mapStatus, l.mapper)
	status := p.status(ctx, cryptStatus, l.mapper)
	if !l.active(before, status) || p.status(ctx, mapStatus, l.mapper) != before || p.layer(device) != l || ctx.Err() != nil {
		return UnknownProtection
	}
	return ActiveLUKS2
}

// PoolProtection checks an existing pool root and optionally a directory
// beneath it. Bind mounts and links cannot substitute a second filesystem.
// No directory is created or repaired. A failed probe exposes no native text.
func PoolProtection(ctx context.Context, mountInfo, pool, directory string) Protection {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return (layerProbe{kernelLayer, mappingStatus}).inspect(ctx, mountInfo, pool, directory)
}

func (p layerProbe) inspect(ctx context.Context, mountInfo, pool, directory string) Protection {
	if !filepath.IsAbs(pool) || filepath.Clean(pool) != pool || pool == "/" || ctx.Err() != nil {
		return UnknownProtection
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, pool, &unix.OpenHow{Flags: unix.O_DIRECTORY | unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return UnknownProtection
	}
	held := os.NewFile(uintptr(fd), "pool")
	defer held.Close()
	return p.pinned(ctx, mountInfo, pool, directory, held)
}

// PinnedPoolProtection classifies the pool already held open by the VM
// disk walk. Check the same mount before and after the device probes.
// The caller retains the descriptor and verifies children on this mount.
func PinnedPoolProtection(ctx context.Context, mountInfo, pool string, held *os.File) Protection {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return (layerProbe{kernelLayer, mappingStatus}).pinned(ctx, mountInfo, pool, "", held)
}

func (p layerProbe) pinned(ctx context.Context, mountInfo, pool, directory string, held *os.File) Protection {
	if held == nil || ctx.Err() != nil || !filepath.IsAbs(pool) || filepath.Clean(pool) != pool || pool == "/" {
		return UnknownProtection
	}
	record, err := PinnedPoolRecord(mountInfo, pool, held)
	m, ok := directoryRecord(record)
	info, e := held.Stat()
	if err != nil || !ok || e != nil || !info.IsDir() || m.device != deviceNumber(info.Sys().(*syscall.Stat_t).Dev) {
		return UnknownProtection
	}
	if directory != "" && directory != pool {
		fd := int(held.Fd())
		rel, e := filepath.Rel(pool, directory)
		if e != nil || filepath.Clean(directory) != directory || !filepath.IsLocal(rel) {
			return UnknownProtection
		}
		open := func() *os.File {
			f, err := unix.Openat2(fd, rel, &unix.OpenHow{Flags: unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_PATH, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS})
			if err != nil {
				return nil
			}
			return os.NewFile(uintptr(f), "directory")
		}
		child := open()
		if child == nil {
			return UnknownProtection
		}
		defer child.Close()
		first, err := child.Stat()
		if err != nil {
			return UnknownProtection
		}
		protection := p.classify(ctx, m.device)
		current := open()
		if current == nil {
			return UnknownProtection
		}
		defer current.Close()
		next, err := current.Stat()
		if err != nil || !os.SameFile(first, next) {
			return UnknownProtection
		}
		return protectedMount(ctx, held, mountInfo, pool, record, protection)
	}
	return protectedMount(ctx, held, mountInfo, pool, record, p.classify(ctx, m.device))
}

func protectedMount(ctx context.Context, held *os.File, mountInfo, pool, record string, result Protection) Protection {
	last, err := PinnedPoolRecord(mountInfo, pool, held)
	if err != nil || last != record || ctx.Err() != nil {
		return UnknownProtection
	}
	return result
}
