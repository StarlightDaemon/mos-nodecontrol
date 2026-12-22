package vmguard

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

// ErrLaunch is the only diagnostic visible to a hook caller. Libvirt
// logs hook errors and can pass them back to a web client.
var ErrLaunch = errors.New("VM start denied. Check local registration, launch history and ownership")

// LaunchGuest is derived from a local administrator's approved registration.
// No domain, path, UID or ledger binding is discovered from the hook input.
type LaunchGuest struct {
	Workload     string       `json:"-"`
	Approval     Approval     `json:"-"`
	Registration Registration `json:"-"`
}

func (LaunchGuest) String() string     { return "[local VM launch approval]" }
func (v LaunchGuest) GoString() string { return v.String() }

// LaunchSet is restricted to a dedicated, fully managed hypervisor.
// Never install this on a host with unrelated guests. Unknown names,
// including aliases of a managed guest or its disk, cannot pass through.
type LaunchSet struct {
	ledger  migration.Ledger
	guests  map[string]LaunchGuest
	gid     uint32
	inspect func(Definition, Approval) (Registration, error)
	caller  func() (launchProcess, error)
}

func (LaunchSet) String() string     { return "[local VM launch scope]" }
func (s LaunchSet) GoString() string { return s.String() }

func canonical(v string) bool {
	u, err := uuid.Parse(v)
	return err == nil && u != uuid.Nil && u.String() == v
}

// NewLaunchSet does not adopt an owner, install a hook or start a guest.
// A complete independent local catalog, a stable ledger location and a
// verified service identity are prerequisites for using this interface.
func NewLaunchSet(l migration.Ledger, entries []LaunchGuest, uid, gid uint32) (LaunchSet, error) {
	if !canonical(l.Node) || !filepath.IsAbs(l.Dir) || filepath.Clean(l.Dir) != l.Dir || l.Dir == "/" ||
		len(entries) == 0 || len(entries) > 256 || uid == 0 || uid >= 65534 || gid == 0 || gid >= 65534 {
		return LaunchSet{}, ErrLaunch
	}
	guests := make(map[string]LaunchGuest, len(entries))
	ids, disks, workloads := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, g := range entries {
		a := g.Approval
		disk := filepath.Join(a.Pool, a.RelativeDisk)
		if g.Registration.binding == ([32]byte{}) || !canonical(g.Workload) || !canonical(a.UUID) || a.RuntimeUID != uid ||
			a.Bridge != "" || !vmName.MatchString(a.Name) || guests[a.Name].Workload != "" || ids[a.UUID] || disks[disk] || workloads[g.Workload] ||
			!safePath(a.Pool) || filepath.Dir(a.Pool) != "/mnt" || !safePath("/"+a.RelativeDisk) {
			return LaunchSet{}, ErrLaunch
		}
		ids[a.UUID], disks[disk], workloads[g.Workload] = true, true, true
		guests[a.Name] = g
	}
	return LaunchSet{l, guests, gid, Definition.Inspect, callingHypervisor}, nil
}

// Never consult the catalog or storage for post-launch and shutdown
// notifications. A failed reconnect can kill a running guest and no
// notification proves an attempt is finished.
func notification(args []string, input io.Reader) bool {
	if len(args) != 4 {
		return false
	}
	op, sub := args[1], args[2]
	if (op == "reconnect" || op == "started") && sub == "begin" || (op == "stopped" || op == "release") && sub == "end" {
		if input != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(input, 1<<20))
		}
		return true
	}
	return false
}

// Hook receives argv without the hook executable name. Its input is
// read-only. It never emits XML, contacts libvirt, performs network I/O or
// waits for the ownership lock.
func (s LaunchSet) Hook(args []string, input io.Reader) error {
	if notification(args, input) {
		return nil
	}
	if len(args) != 4 {
		return ErrLaunch
	}
	name, op, sub, detail := args[0], args[1], args[2], args[3]
	if (op != "prepare" && op != "start") || sub != "begin" || detail != "-" || s.inspect == nil || s.caller == nil || input == nil {
		return ErrLaunch
	}
	g, known := s.guests[name]
	if !known {
		return ErrLaunch
	}
	p, err := s.caller()
	if err != nil || !p.valid() {
		return ErrLaunch
	}
	raw, err := io.ReadAll(io.LimitReader(input, (128<<10)+1))
	if err != nil || len(raw) > 128<<10 {
		return ErrLaunch
	}
	a := g.Approval
	d, domainID, err := parseLaunch(string(raw), op == "start", a.RuntimeUID, s.gid)
	if err != nil || !d.approved(a) {
		return ErrLaunch
	}
	current, err := s.inspect(d, a)
	if err != nil {
		return ErrLaunch
	}
	guard, err := g.Registration.Guard(s.ledger, g.Workload, current)
	if err != nil {
		return ErrLaunch
	}
	key := p.binding(domainID, s.gid)
	verify := func() error {
		observed, e := s.inspect(d, a)
		again, ce := s.caller()
		if e != nil || ce != nil || again != p || current.Check(observed) != nil {
			return ErrLaunch
		}
		return nil
	}
	if op == "prepare" {
		err = guard.PrepareNative(key, verify)
	} else {
		err = guard.AdmitNative(key, verify)
	}
	if err != nil {
		return ErrLaunch
	}
	return nil
}

type launchProcess struct {
	Boot   string
	PID    int
	Since  uint64
	Daemon string
}

func (p launchProcess) valid() bool {
	return canonical(p.Boot) && p.PID > 1 && p.Since > 0 && (p.Daemon == "/usr/sbin/libvirtd" || p.Daemon == "/usr/sbin/virtqemud")
}

func (p launchProcess) binding(domainID string, gid uint32) [32]byte {
	raw, _ := json.Marshal(struct {
		Process launchProcess
		Domain  string
		GID     uint32
	}{p, domainID, gid})
	return sha256.Sum256(raw)
}
