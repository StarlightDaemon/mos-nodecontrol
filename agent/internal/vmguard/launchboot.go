package vmguard

import (
	"bytes"
	"io"
	"os"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"golang.org/x/sys/unix"
)

const catalogName = "launch-v1"

type launchHost struct {
	system              localSystem
	boot, runDir, pools string
	caller              func() (launchProcess, error)
	inspect             func(Definition, Approval) (Registration, error)
}

func localLaunchHost() (launchHost, error) {
	if os.Geteuid() != 0 {
		return launchHost{}, ErrLaunch
	}
	version, err := mos.ReadRelease("/etc/mos-release.json")
	if err != nil || !mos.Compatible(version) {
		return launchHost{}, ErrLaunch
	}
	boot, err := smallProcessFile("/proc/sys/kernel/random/boot_id")
	if err != nil || !canonical(strings.TrimSpace(boot)) {
		return launchHost{}, ErrLaunch
	}
	return launchHost{localSystem{mountinfo: "/proc/self/mountinfo"}, strings.TrimSpace(boot), "/run/mos-nodecontrol-vm", "/mnt", callingHypervisor, Definition.Inspect}, nil
}

func (h launchHost) directory(exclusive bool) (*os.File, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, h.runDir, &unix.OpenHow{
		Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, ErrLaunch
	}
	dir := os.NewFile(uintptr(fd), "VM launch catalog")
	o, err := identify(fd, true, 0)
	flags := unix.LOCK_SH
	if exclusive {
		flags = unix.LOCK_EX
	}
	if err != nil || !privateObject(dir, o, h.system, 0700) || unix.Flock(fd, flags|unix.LOCK_NB) != nil {
		dir.Close()
		return nil, ErrLaunch
	}
	return dir, nil
}

func (h launchHost) load(dir *os.File) (catalog, error) {
	fd := int(dir.Fd())
	var st unix.Statx_t
	if unix.Statx(fd, catalogName, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, unix.STATX_SIZE, &st) != nil ||
		st.Mask&unix.STATX_SIZE == 0 || st.Size == 0 || st.Size > catalogLimit {
		return catalog{}, ErrLaunch
	}
	f, obj, err := heldChild(fd, catalogName, false, st.Size)
	if err != nil {
		return catalog{}, ErrLaunch
	}
	defer f.Close()
	if !privateObject(f, obj, h.system, 0600) {
		return catalog{}, ErrLaunch
	}
	raw, err := io.ReadAll(io.LimitReader(f, catalogLimit+1))
	if err != nil || uint64(len(raw)) != st.Size {
		return catalog{}, ErrLaunch
	}
	return decodeCatalog(raw, h.boot)
}

// PublishForBoot is reserved for trusted enrollment under native exclusion.
// It only uses an existing private run directory. Verify that every approved
// identity has a matching ledger entry. Never adopt, create a ledger, or
// replace a catalog. A short write leaves startup blocked.
func (s LaunchSet) PublishForBoot() error {
	h, err := localLaunchHost()
	if err != nil {
		return ErrLaunch
	}
	return h.publish(s)
}

func (h launchHost) publish(s LaunchSet) error {
	c, err := s.catalogFor(h.boot)
	if err != nil {
		return ErrLaunch
	}
	dir, err := h.directory(true)
	if err != nil {
		return ErrLaunch
	}
	defer dir.Close()
	v, err := h.system.openVault(c, h.pools)
	if err != nil {
		return ErrLaunch
	}
	defer v.dir.Close()
	c.Authority = v.pin
	for _, g := range s.guests {
		l := migration.Ledger{Dir: v.path(), Node: c.Node}
		guard, err := l.BindVM(g.Workload, g.Registration.binding)
		if err != nil {
			return ErrLaunch
		}
		active, err := guard.Outstanding()
		if err != nil || active != (migration.VMRun{}) {
			return ErrLaunch
		}
	}
	payload, err := c.encode()
	if err != nil {
		return ErrLaunch
	}
	fd, err := unix.Openat2(int(dir.Fd()), catalogName, &unix.OpenHow{
		Flags: unix.O_WRONLY | unix.O_CLOEXEC | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW, Mode: 0600,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS,
	})
	if err == nil {
		f := os.NewFile(uintptr(fd), "private VM launch catalog")
		n, werr := f.Write(payload)
		syncErr := f.Sync()
		closeErr := f.Close()
		if werr != nil || n != len(payload) || syncErr != nil || closeErr != nil || dir.Sync() != nil {
			return ErrLaunch
		}
	} else if err != unix.EEXIST {
		return ErrLaunch
	}
	observed, err := h.load(dir)
	if err != nil {
		return ErrLaunch
	}
	again, err := observed.encode()
	if err != nil || !bytes.Equal(payload, again) {
		return ErrLaunch
	}
	return nil
}

// RunLaunchHook is the only entry point of the standalone executable.
// No environment-selected paths, command-line configuration or MOS API.
func RunLaunchHook(args []string, input io.Reader) error {
	if notification(args, input) {
		return nil
	}
	if len(args) != 4 || (args[1] != "prepare" && args[1] != "start") || args[2] != "begin" || args[3] != "-" || input == nil || !vmName.MatchString(args[0]) {
		return ErrLaunch
	}
	h, err := localLaunchHost()
	if err != nil {
		return ErrLaunch
	}
	return h.launch(args, input)
}

func (h launchHost) launch(args []string, input io.Reader) error {
	if h.caller == nil || h.inspect == nil {
		return ErrLaunch
	}
	p, err := h.caller()
	if err != nil || !p.valid() || p.Boot != h.boot {
		return ErrLaunch
	}
	dir, err := h.directory(false)
	if err != nil {
		return ErrLaunch
	}
	defer dir.Close()
	c, err := h.load(dir)
	if err != nil {
		return ErrLaunch
	}
	v, err := h.system.openVault(c, h.pools)
	if err != nil {
		return ErrLaunch
	}
	defer v.dir.Close()
	s, err := c.set(v.protection)
	if err != nil {
		return ErrLaunch
	}
	s.ledger.Dir = v.path()
	s.inspect = h.inspect
	s.caller = func() (launchProcess, error) {
		current, err := h.caller()
		if err != nil || current != p {
			return launchProcess{}, ErrLaunch
		}
		// The exact ledger directory must still be reachable at its approved
		// location, including during the check under the ownership lock.
		check, err := h.system.openVault(c, h.pools)
		if err != nil {
			return launchProcess{}, ErrLaunch
		}
		check.dir.Close()
		return current, nil
	}
	return s.Hook(args, input)
}
