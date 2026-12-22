package control

// Automatic moves (OL-059, D-045, D-046). A plan only reads: it stops nothing
// and writes nothing but its task record, and it asks the destination for
// facts through one signed, read-only request. The automatic move runs the
// existing preparation, placement check and move in order and stops at the
// first refusal. It adds no operation to the root helper, and every check of
// the three steps still runs on both servers.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// PlanPrefix starts the task event that carries a plan as JSON.
const PlanPrefix = "plan "

// Margins added to what was measured. A limit set on the workload is used as
// it is; measured use gets a quarter more and at least 64 MiB.
const (
	marginMiB     = 64
	marginPercent = 25
)

var errOldPlanner = errors.New("the destination runs an older MOS NodeControl that cannot plan moves; update it, or use advanced mode")

// Tie is one thing that binds the workload to its source server.
type Tie struct {
	Class   string `json:"class"`   // "networked", "local" or "setting"
	What    string `json:"what"`    // the thing, in words
	Fix     string `json:"fix"`     // what the operator can do
	Refused bool   `json:"refused"` // preparation or the move refuses it today
}

// Check is one destination check that preparation and the placement check make.
type Check struct {
	What   string `json:"what"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
	// Unknown: the check could not be made yet (OK is false, so Move is
	// not offered); the page says "Not known yet" instead of "Fails".
	Unknown bool `json:"unknown,omitempty"`
	// Only the memory check may be answered at confirmation. The source
	// sends the chosen amount through the destination check before writing.
	MemoryAvailableMiB uint64 `json:"memory_available_mib,omitempty"`
}

// MovePlan is what the plan task records. Sizes are MiB; a nil memory means
// it could not be read, and the page asks the operator.
type MovePlan struct {
	ListedBackups   *int          `json:"listed_backups,omitempty"`
	HostNeeds       *hostNeeds    `json:"host_needs,omitempty"`
	Network         *networkRoute `json:"network_mapping,omitempty"`
	ReviewID        string        `json:"review_id,omitempty"`
	ReviewUntil     string        `json:"review_until,omitempty"`
	SourceState     string        `json:"source_state,omitempty"`
	Kind            string        `json:"kind"`
	Name            string        `json:"name"`
	Destination     string        `json:"destination"`
	MemoryMiB       *uint64       `json:"memory_mib"`
	MemoryFrom      string        `json:"memory_from"` // "limit", "measured" or ""
	MemoryQuestion  string        `json:"memory_question,omitempty"`
	SizeMiB         *uint64       `json:"size_mib"`
	ArchiveMiB      *uint64       `json:"archive_mib"`
	ExpandedMiB     *uint64       `json:"expanded_mib"`
	BindDirectory   string        `json:"bind_directory,omitempty"`
	SourcePool      string        `json:"source_pool"`
	DestinationPool string        `json:"destination_pool"`
	Ties            []Tie         `json:"ties"`
	Checks          []Check       `json:"checks"`
	OnSource        []string      `json:"on_source"`
	OnDestination   []string      `json:"on_destination"`
	Stop            string        `json:"stop"`
	Ready           bool          `json:"ready"`
	Blocked         string        `json:"blocked,omitempty"`
	OldDestination  bool          `json:"old_destination,omitempty"`
	// Suggestion ranks the linked servers that would take this move (D-068);
	// advice only.
	Suggestion *DestinationPick `json:"suggestion,omitempty"`
	// Saved is set when this server already holds a move profile for the
	// workload: memory_mib, archive_mib and expanded_mib above are then its
	// saved figures, and Saved also carries what the plan measured now
	// (D-083).
	Saved *SavedFigures `json:"saved,omitempty"`

	portsWanted []string
	proof       planProof
}

// SavedFigures are the budgets saved when the workload was first prepared
// on this server, beside the figures the plan works out now (nil when they
// could not be read). Sizes are MiB.
type SavedFigures struct {
	MemoryMiB           uint64  `json:"memory_mib"`
	ArchiveMiB          uint64  `json:"archive_mib"`
	ExpandedMiB         uint64  `json:"expanded_mib"`
	MeasuredMemoryMiB   *uint64 `json:"measured_memory_mib"`
	MeasuredMemoryFrom  string  `json:"measured_memory_from"`
	MeasuredArchiveMiB  *uint64 `json:"measured_archive_mib"`
	MeasuredExpandedMiB *uint64 `json:"measured_expanded_mib"`
}

// increaseLimits is where the administrator raises saved storage limits and
// the saved memory figure (page/src/Plugin.vue, Moves card; the action
// increase-storage).
const increaseLimits = "on that server's own MOS NodeControl page: Manage → Moves → Move memory and storage limits, choose the workload, enter larger figures, Save increased limits"

// useSaved puts the saved figures in the plan in place of the ones it
// worked out, and says when the workload has outgrown them.
func (p *MovePlan) useSaved(saved Profile) {
	m, a, e := ceilingMiB(saved.Guest.Memory), ceilingMiB(saved.Guest.Archive), ceilingMiB(saved.Guest.Expanded)
	p.Saved = &SavedFigures{MemoryMiB: m, ArchiveMiB: a, ExpandedMiB: e, MeasuredMemoryMiB: p.MemoryMiB, MeasuredMemoryFrom: p.MemoryFrom,
		MeasuredArchiveMiB: p.ArchiveMiB, MeasuredExpandedMiB: p.ExpandedMiB}
	if p.SizeMiB != nil && (*p.SizeMiB > a || *p.SizeMiB > e) {
		p.Ties = append(p.Ties, Tie{"setting",
			fmt.Sprintf("the workload's data is %d MiB now, more than the move storage limits saved for it on this server (%d MiB archive, %d MiB unpacked data)", *p.SizeMiB, a, e),
			"raise both limits on this server (" + increaseLimits + "), and on the destination too if it already has this workload prepared; then plan again", true})
	}
	// More memory than saved does not refuse (D-084): the saved figure sets
	// no limit on the workload, and the destination's free-memory check still
	// runs with it. The measured figure carries a margin, so it may fit.
	if p.MemoryMiB != nil && *p.MemoryMiB > m {
		p.Ties = append(p.Ties, Tie{"setting",
			fmt.Sprintf("the workload needs about %d MiB of memory now, more than the %d MiB saved for it when it was first prepared", *p.MemoryMiB, m),
			fmt.Sprintf("the destination's free-memory check uses the saved %d MiB. To check for more, raise the saved memory figure on this server (%s), and on the destination too if it already has this workload prepared; then plan again", m, increaseLimits), false})
	}
	p.MemoryMiB, p.ArchiveMiB, p.ExpandedMiB = &m, &a, &e
	p.MemoryFrom, p.MemoryQuestion = "saved", ""
}

// planAsk is the body of the signed, read-only plan-facts request: the
// workload as the placement check describes it, and the ports it publishes.
type planAsk struct {
	ProtectedCompose bool            `json:"protected_compose,omitempty"`
	ProtectedLXC     bool            `json:"protected_lxc,omitempty"`
	Segment          *networkSegment `json:"network_segment,omitempty"`
	Kind             string          `json:"kind"`
	Name             string          `json:"name"`
	Guest            migration.Guest `json:"guest"`
	Ports            []string        `json:"ports,omitempty"`
	Spec             json.RawMessage `json:"spec,omitempty"`
}

// planFacts is the destination's answer. The destination runs the placement
// check itself and returns its reasons and the figures the plan shows; like
// PlacementCapacity, it keeps its native details (interfaces, addresses,
// other workloads, listening ports) to itself.
type planFacts struct {
	ProtectedCompose bool          `json:"protected_compose,omitempty"`
	ProtectedLXC     bool          `json:"protected_lxc,omitempty"`
	NeedsSegment     bool          `json:"needs_segment,omitempty"`
	ReturnRevision   string        `json:"return_revision,omitempty"`
	StorageIssue     bool          `json:"storage_issue,omitempty"`
	NetworkConflict  bool          `json:"network_conflict,omitempty"`
	Network          *networkRoute `json:"network_mapping,omitempty"`
	StoppedLXC       bool          `json:"stopped_lxc,omitempty"`
	MappingRevision  string        `json:"mapping_revision,omitempty"`
	Reasons          []string      `json:"reasons"`
	MOS              string        `json:"mos"`
	Architecture     string        `json:"architecture"`
	Pool             string        `json:"pool"`
	Memory           uint64        `json:"available_memory_bytes"`
	Space            uint64        `json:"available_pool_bytes"`
	PortsInUse       []string      `json:"ports_in_use"`
	Compose          string        `json:"compose,omitempty"` // refusal of the destination Compose mapping; "" when it passed
	Prepared         bool          `json:"prepared,omitempty"`
	// Tags are the destination's placement tags (D-067); missing from an
	// older destination, which a rule then counts as not met.
	Tags []string `json:"tags"`
	// OtherSource means the destination has no permission from the
	// saved profile or an unused direct return for this source.
	// Missing from 0.9.22 and older destinations: not known, the plan stays
	// as it was (OL-079).
	OtherSource bool `json:"other_source,omitempty"`
	// SavedLower: the destination has this workload prepared from the asking
	// server with a saved figure below the one the plan asks with, so its
	// move check would refuse until the figure is raised there (D-084). It
	// carries the three figures the destination saved. Missing from 0.9.25
	// and older destinations: not known, the plan stays as it was (OL-082
	// note 5).
	SavedLower *savedLower `json:"saved_lower,omitempty"`
	// SavedCovers: the same preparation, with every saved figure at or above
	// the one the plan asks with. It lets a ready plan show that the
	// comparison was made, and with which figures. Missing from 0.9.26 and
	// older destinations: the plan then lists no such line, as before.
	SavedCovers *savedLower `json:"saved_covers,omitempty"`
}

// savedLower is what a destination saved for a workload it has prepared.
type savedLower struct {
	MemoryMiB   uint64 `json:"memory_mib"`
	ArchiveMiB  uint64 `json:"archive_mib"`
	ExpandedMiB uint64 `json:"expanded_mib"`
}

var portPattern = regexp.MustCompile(`^(tcp|udp)/[0-9]{1,5}$`)

// publishedPattern is one published port as the runtime helper writes it
// (published_ports in runtime.py): protocol, address (empty when none is
// named), port.
var publishedPattern = regexp.MustCompile(`^(tcp|udp)/[0-9A-Fa-f:.]{0,45}/[0-9]{1,5}$`)

// moveSteps are the automatic move's three steps. Tests replace them.
type moveSteps struct {
	prepare func(context.Context, Command, func(int, string) error) error
	check   func(context.Context, Command, string) (string, error)
	move    func(context.Context, string, string, string, func(int, string) error) error
}

// planHooks lets tests replace what the plan reads from the system.
type planHooks struct {
	vmPool            *vmPoolProbes
	vmSpace           func(string, string) (uint64, error)
	volumeID          func(string) string
	cgroup, proc, net string
	space             uint64
	native            func(context.Context, ...string) (string, error)
	inventory         func(context.Context) inventory.Snapshot
	digest            func(context.Context, string) (string, bool, error)
	compose           func(context.Context, composePlacement, string, string, string) (composeFiles, error)
	steps             *moveSteps
}

func mib(bytes uint64) uint64 { return (bytes + 1<<20 - 1) >> 20 }
func withMargin(m uint64) uint64 {
	return m + max(m*marginPercent/100, marginMiB)
}

func (s *Service) root(test, real string) string {
	if test != "" {
		return test
	}
	return real
}

// listeningV4 is this server's listening IPv4 TCP sockets, as
// "tcp/<address>/<port>" (migration.PortsTaken reads them). /proc/net/tcp
// prints the address as the kernel holds it, read as one number on this
// machine: on amd64 and arm64, the two machines this agent is built for, the
// first part of the address is the lowest byte. An address read the wrong way
// round on another machine could only miss a collision, never invent one for
// a loopback address, and "all addresses" reads the same either way.
func listeningV4(root string) []string {
	out := []string{}
	raw, err := readSmall(filepath.Join(root, "net", "tcp"), 4<<20)
	if err != nil {
		return out
	}
	for i, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 4 || f[3] != "0A" {
			continue
		}
		addr, port, ok := strings.Cut(f[1], ":")
		if !ok || len(addr) != 8 {
			continue
		}
		a, errA := strconv.ParseUint(addr, 16, 32)
		n, errP := strconv.ParseUint(port, 16, 16)
		if errA != nil || errP != nil {
			continue
		}
		out = append(out, fmt.Sprintf("tcp/%d.%d.%d.%d/%d", byte(a), byte(a>>8), byte(a>>16), byte(a>>24), n))
	}
	return out
}

// publishedOf reads the ports a Compose definition publishes, in the form of
// migration.Target.Published. What it cannot read it leaves out: the port is
// then not judged.
func publishedOf(spec []byte) []string {
	var doc struct {
		Services map[string]json.RawMessage `json:"services"`
	}
	out := []string{}
	if len(spec) == 0 || json.Unmarshal(spec, &doc) != nil {
		return out
	}
	// A text value, or the given default when the key is absent. Anything
	// else (a number, null, a list) makes the entry one of another form.
	text := func(port map[string]json.RawMessage, key, absent string) (string, bool) {
		raw, ok := port[key]
		if !ok {
			return absent, true
		}
		var v string
		if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &v) != nil {
			return "", false
		}
		return v, true
	}
	for _, raw := range doc.Services {
		var svc struct {
			Ports []json.RawMessage `json:"ports"`
		}
		if json.Unmarshal(raw, &svc) != nil {
			continue
		}
		for _, raw := range svc.Ports {
			var port map[string]json.RawMessage
			if json.Unmarshal(raw, &port) != nil {
				continue
			}
			proto, ok1 := text(port, "protocol", "tcp")
			host, ok2 := text(port, "host_ip", "")
			number := string(port["published"])
			if v, ok := text(port, "published", ""); ok {
				number = v
			}
			if entry := proto + "/" + host + "/" + number; ok1 && ok2 && publishedPattern.MatchString(entry) {
				out = append(out, entry)
			}
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	return out[:min(len(out), 256)]
}

// --- source facts -----------------------------------------------------------

// readSmall reads a file that must be a small regular file, without following
// a link at its last component.
func readSmall(path string, limit int64) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	// procfs may report size zero. sysfs may advertise a full page even
	// for a short address. Bound the actual read as well as the file size.
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, errors.New("not a small regular file")
	}
	b := make([]byte, limit+1)
	n := 0
	for n < len(b) {
		m, err := f.Read(b[n:])
		n += m
		if err != nil && err != io.EOF {
			return nil, err
		}
		if err != nil || m == 0 {
			break
		}
	}
	if int64(n) > limit {
		return nil, errors.New("file too large")
	}
	return b[:n], nil
}

// cgroupMemory reads memory.max and memory.current of one cgroup folder.
// The limit is 0 when the cgroup has none ("max").
func cgroupMemory(dir string) (limit, current uint64, err error) {
	raw, err := readSmall(filepath.Join(dir, "memory.max"), 64)
	if err != nil {
		return 0, 0, err
	}
	if v := strings.TrimSpace(string(raw)); v != "max" {
		if limit, err = strconv.ParseUint(v, 10, 64); err != nil {
			return 0, 0, err
		}
	}
	raw, err = readSmall(filepath.Join(dir, "memory.current"), 64)
	if err != nil {
		return 0, 0, err
	}
	current, err = strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	return limit, current, err
}

// firstCgroup returns the first of the folders that holds a cgroup.
func firstCgroup(dirs ...string) string {
	for _, d := range dirs {
		if _, err := os.Lstat(filepath.Join(d, "memory.max")); err == nil {
			return d
		}
	}
	return ""
}

// parseBytes reads an LXC memory value: bytes, or a number with K, M or G.
func parseBytes(v string) (uint64, bool) {
	v = strings.TrimSpace(v)
	shift := 0
	if n := len(v); n > 0 {
		switch v[n-1] {
		case 'K', 'k':
			shift = 10
		case 'M', 'm':
			shift = 20
		case 'G', 'g':
			shift = 30
		}
		if shift > 0 {
			v = v[:n-1]
		}
	}
	n, err := strconv.ParseUint(v, 10, 64)
	if err != nil || n == 0 || n > 1<<50>>shift {
		return 0, false
	}
	return n << shift, true
}

var hexID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// memoryFor works out the memory to plan for: the workload's own limit when
// it has one, otherwise measured use plus the margin. It never guesses: when
// neither can be read, the operator is asked. configured is a limit already
// read from the workload's configuration (0 when none).
func (s *Service) memoryFor(ctx context.Context, kind, name string, configured uint64) (*uint64, string, string) {
	if configured > 0 {
		v := mib(configured)
		return &v, "limit", ""
	}
	cg := s.root(s.hooks().cgroup, "/sys/fs/cgroup")
	var dirs []string
	if kind == "lxc" {
		// cgroup v2 layouts used by LXC 4 and later (revisit after lab results).
		if d := firstCgroup(filepath.Join(cg, "lxc.payload."+name), filepath.Join(cg, "lxc.payload", name)); d != "" {
			dirs = []string{d}
		}
		if len(dirs) == 0 {
			return nil, "", "The memory the container uses could not be read (it must be running, or have a memory limit). Enter the memory to reserve on the destination."
		}
	} else {
		out, err := s.nativeRead(ctx, "docker", "ps", "-q", "--no-trunc", "--filter", "label=com.docker.compose.project=compose_"+name)
		if err == nil {
			for _, line := range strings.Fields(out) {
				if !hexID.MatchString(line) {
					err = errors.New("unexpected container ID")
					break
				}
				// cgroupfs and systemd drivers (revisit after lab results).
				d := firstCgroup(filepath.Join(cg, "docker", line), filepath.Join(cg, "system.slice", "docker-"+line+".scope"))
				if d == "" {
					err = errors.New("cgroup not found")
					break
				}
				dirs = append(dirs, d)
			}
		}
		if err != nil || len(dirs) == 0 {
			return nil, "", "The memory the project uses could not be read (it must be running). Enter the memory to reserve on the destination."
		}
	}
	var limits, current uint64
	limited := true
	for _, dir := range dirs {
		l, c, err := cgroupMemory(dir)
		if err != nil {
			return nil, "", "The memory the workload uses could not be read. Enter the memory to reserve on the destination."
		}
		limited = limited && l > 0
		limits += l
		current += c
	}
	if limited {
		v := mib(limits)
		return &v, "limit", ""
	}
	v := withMargin(mib(current))
	return &v, "measured", ""
}

func (s *Service) hooks() planHooks {
	if s.plan != nil {
		return *s.plan
	}
	return planHooks{}
}

// nativeRead runs a fixed, read-only native command (lxc-config, docker ps,
// docker volume inspect, du) and returns its output.
func (s *Service) nativeRead(ctx context.Context, args ...string) (string, error) {
	if h := s.hooks(); h.native != nil {
		return h.native(ctx, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func (s *Service) readInventory(ctx context.Context) inventory.Snapshot {
	if h := s.hooks(); h.inventory != nil {
		return h.inventory(ctx)
	}
	return s.Federation.Inventory.Read(ctx)
}

func (s *Service) planCompose(ctx context.Context, p composePlacement, side, data, digest string, discover bool) (composeFiles, error) {
	if h := s.hooks(); h.compose != nil {
		return h.compose(ctx, p, side, data, digest)
	}
	return s.composeFiles(ctx, p, side, data, digest, discover)
}

func (s *Service) stackDigest(ctx context.Context, name string) (string, bool, error) {
	if h := s.hooks(); h.digest != nil {
		return h.digest(ctx, name)
	}
	return s.Federation.Inventory.StackDigest(ctx, name)
}

// sizeOf is the apparent size of the folders, counted the way the move's own
// storage check counts them.
func (s *Service) sizeOf(ctx context.Context, paths []string) (*uint64, error) {
	out, err := s.nativeRead(ctx, append([]string{"du", "--bytes", "--summarize", "--total", "--one-file-system", "--"}, paths...)...)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(out, "\n")
	total, err := strconv.ParseUint(strings.SplitN(lines[len(lines)-1], "\t", 2)[0], 10, 64)
	if err != nil {
		return nil, err
	}
	v := mib(total)
	return &v, nil
}

// portable is what preparation keeps of an LXC configuration (the FIELDS of
// runtime/provision.py).
var portable = map[string]bool{"lxc.arch": true, "lxc.include": true, "lxc.net.0.type": true, "lxc.net.0.macvlan.mode": true,
	"lxc.net.0.flags": true, "lxc.net.0.link": true, "lxc.net.0.name": true, "lxc.net.0.hwaddr": true, "lxc.tty.max": true,
	"lxc.pty.max": true, "lxc.start.auto": true, "lxc.start.delay": true, "lxc.start.order": true,
	"lxc.cgroup2.memory.max": true, "lxc.cgroup2.memory.swap.max": true,
	"lxc.rootfs.path": true, "lxc.uts.name": true, "lxc.hook.pre-start": true}

var networkedFS = map[string]bool{"nfs": true, "nfs4": true, "cifs": true, "smb3": true, "smbfs": true}

// lxcFacts is what the plan reads from a container's configuration.
type lxcFacts struct {
	ties                   []Tie
	network, address, mode string
	memory                 uint64
}

// webLink is the web link MOS NodeControl carries to the destination
// (runtime/provision.py WEB_LINK): http:// or https:// only, because MOS
// opens it with window.open.
var webLink = regexp.MustCompile(`^https?://[A-Za-z0-9\[\]._~:/?#@!$&'()*+,;=%-]{1,248}$`)

// lxcTies sorts what binds a container to its server, from its configuration.
func lxcTies(config []byte) lxcFacts {
	var f lxcFacts
	sc := bufio.NewScanner(strings.NewReader(string(config)))
	link := false
	for sc.Scan() {
		raw := sc.Text()
		if v, ok := strings.CutPrefix(raw, "#container_webui="); ok && !link {
			// MOS reads the first such line, trimmed.
			link = true
			if v = strings.TrimSpace(v); v != "" && !webLink.MatchString(v) {
				f.ties = append(f.ties, Tie{"setting", "a web link in MOS that is not an http:// or https:// address",
					"it is left behind: the container moves without it; set the link again in MOS on the destination", false})
			}
		}
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok {
			f.ties = append(f.ties, Tie{"setting", "a configuration line without a value", "remove or complete it in MOS", true})
			continue
		}
		switch {
		case key == "lxc.net.0.type":
			f.mode = value
		case key == "lxc.net.0.link":
			f.network = value
		case key == "lxc.net.0.hwaddr":
			f.address = value
		case key == "lxc.cgroup2.memory.max":
			f.memory, _ = parseBytes(value)
		case key == "lxc.mount.entry":
			fields := strings.Fields(value)
			if len(fields) >= 3 && networkedFS[fields[2]] {
				f.ties = append(f.ties, Tie{"networked", fmt.Sprintf("a %s mount from %s", strings.ToUpper(fields[2]), fields[0]),
					"set up the same share on the destination and mount it there; carrying networked mounts over is planned", true})
			} else if len(fields) >= 1 {
				f.ties = append(f.ties, Tie{"local", "a folder of this server mounted into the container (" + fields[0] + ")",
					"remove the mount, or move its data into the container; mounts are not carried over", true})
			}
			continue
		case strings.HasPrefix(key, "lxc.cgroup.devices") || strings.HasPrefix(key, "lxc.cgroup2.devices"):
			f.ties = append(f.ties, Tie{"local", "access to a device of this server (" + value + ")", "remove the device access; devices are not carried over", true})
			continue
		case strings.HasPrefix(key, "lxc.net.") && !strings.HasPrefix(key, "lxc.net.0."):
			f.ties = append(f.ties, Tie{"local", "a second network interface", "keep one interface; only one is carried over", true})
			continue
		case strings.HasPrefix(key, "lxc.net.0.ipv4") || strings.HasPrefix(key, "lxc.net.0.ipv6"):
			f.ties = append(f.ties, Tie{"local", "a fixed address set in the container's configuration (" + value + ")",
				"set the address inside the container, or reserve it in DHCP for the container's fixed MAC", true})
			continue
		}
		if !portable[key] {
			f.ties = append(f.ties, Tie{"setting", "the setting " + key, "remove it in MOS; preparation carries over only the settings listed in docs/OPERATOR.md", true})
		}
	}
	if f.address == "" {
		f.ties = append(f.ties, Tie{"setting", "no fixed MAC address", "give the container a fixed MAC address in MOS", true})
	}
	return f
}

// composeTie turns a refusal of the source Compose mapping into a tie.
func composeTie(reason string) Tie {
	r := strings.TrimSpace(strings.TrimPrefix(reason, "Compose mapping: "))
	switch {
	case strings.Contains(r, "another container shares workload data"):
		return Tie{"setting", "another container uses this data folder",
			"check mounts on running and stopped containers. Use a folder that belongs only to this project and plan again", true}
	case strings.Contains(r, "nested or independently mounted data refused"):
		return Tie{"setting", "the data folder crosses a separate mount",
			"check the mount points above and inside the folder. Select a dedicated folder on the same pool and plan again", true}
	case strings.Contains(r, "a pinned image could not be verified locally"):
		return Tie{"setting", "a pinned image could not be verified on the source",
			"check Docker and make the exact image digest available on both servers before planning again", true}
	case strings.Contains(r, "unmanaged or anonymous volume"), strings.Contains(r, "external"), strings.Contains(r, "driver"):
		return Tie{"networked", "a volume that is external, anonymous or uses a volume driver (for example NFS or SMB)",
			"use a project-owned local volume, or set up the same share on the destination; carrying networked volumes over is planned", true}
	case strings.Contains(r, "dedicated data root"), strings.Contains(r, "dedicated application data directory"):
		return Tie{"setting", "the project's bind folders are not all in one data folder that holds nothing else",
			"put every bind folder under one data folder on the pool, name that folder, and plan again", true}
	case strings.Contains(r, "unsupported port mapping"):
		return Tie{"local", "a port published on one address of this server", "publish the port on all addresses, or on 127.0.0.1", true}
	case strings.Contains(r, "unexpected"), strings.Contains(r, "environment"), strings.Contains(r, "variable"):
		return Tie{"local", "a setting such as host networking, devices, privileges, environment files or variables", "remove it from the project", true}
	case strings.Contains(r, "uses the network of"):
		return Tie{"local", r, "keep both containers on one server: change the other container, or remove the shared network; moving such a pair together is not built yet", true}
	case strings.Contains(r, "registry digest"):
		return Tie{"setting", "an image that is not pinned to one registry digest", "pull the image from a registry so it has one digest", true}
	}
	return Tie{"setting", r, "change the project in MOS", true}
}

// bindFolderTie is composeTie, except when the Bind data folder field of
// the plan is the fix: then it says so (LR-015 W-5).
func bindFolderTie(reason, entered string) Tie {
	switch {
	case strings.Contains(reason, "enter a dedicated folder in the Bind data folder field"):
		return Tie{"setting", "the project needs a manual bind folder mapping",
			"enter a dedicated folder in the Bind data folder field only if the entire folder belongs to this project, then plan again", true}
	case strings.Contains(reason, "every bind directory must be under the selected data directory") && entered == "":
		return Tie{"setting", "the project has bind folders, and no bind data folder is entered for this plan",
			"enter the folder on this server's pool that holds all of the project's bind folders (relative to the pool) in the Bind data folder field, then plan again", true}
	case strings.Contains(reason, "every bind directory must be under the selected data directory"):
		return Tie{"setting", "a bind folder of the project is not under the bind data folder entered (" + entered + ")",
			"enter the folder on this server's pool that holds all of the project's bind folders in the Bind data folder field, or put them under one folder; for a project that MOS NodeControl moved to this server, leave the field empty (its bind folders are in the plugin's own folder here); then plan again", true}
	case strings.Contains(reason, "leave the bind directory empty for named-volume-only projects"):
		return Tie{"setting", "a bind data folder is entered, but the project has no bind folders",
			"leave the Bind data folder field empty and plan again", true}
	}
	return composeTie(reason)
}

// validMAC mirrors the helper's target check: unicast, not all zeros.
var macPattern = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)

func validMAC(v string) bool {
	if !macPattern.MatchString(v) || v == "00:00:00:00:00:00" {
		return false
	}
	b, _ := strconv.ParseUint(v[:2], 16, 8)
	return b&1 == 0
}

// listening reads the TCP and UDP ports this server listens on.
func listening(root string) []string {
	ports := []string{}
	for _, proto := range []string{"tcp", "tcp6", "udp", "udp6"} {
		raw, err := readSmall(filepath.Join(root, "net", proto), 4<<20)
		if err != nil {
			continue
		}
		for i, line := range strings.Split(string(raw), "\n") {
			f := strings.Fields(line)
			if i == 0 || len(f) < 4 {
				continue
			}
			// A listening TCP socket is in state 0A; a bound UDP socket in 07.
			if (strings.HasPrefix(proto, "tcp") && f[3] != "0A") || (strings.HasPrefix(proto, "udp") && f[3] != "07") {
				continue
			}
			if i := strings.LastIndexByte(f[1], ':'); i >= 0 {
				if n, err := strconv.ParseUint(f[1][i+1:], 16, 16); err == nil {
					ports = append(ports, strings.TrimSuffix(proto, "6")+"/"+strconv.FormatUint(n, 10))
				}
			}
		}
	}
	return ports
}

// --- destination facts (signed, read-only) ------------------------------------

func (s *Service) planFacts(ctx context.Context, actor string, q planAsk) (planFacts, error) {
	var f planFacts
	if (q.Kind != "lxc" && q.Kind != "compose") || q.ProtectedLXC && q.Kind != "lxc" ||
		q.ProtectedCompose && q.Kind != "compose" || !inventory.ValidAction(q.Kind, q.Name, "start") ||
		q.Guest.Kind != q.Kind || q.Guest.Name != q.Name || len(q.Ports) > 256 {
		return f, errors.New("invalid plan request")
	}
	for _, port := range q.Ports {
		if !portPattern.MatchString(port) {
			return f, errors.New("invalid plan request")
		}
	}
	if err := s.writeAuthority(ctx, actor); err != nil {
		return f, err
	}
	if q.Kind == "lxc" {
		local, err := s.destinationNetwork(q.Guest.Network, q.Segment)
		if errors.Is(err, errSegmentMissing) && q.Segment != nil && q.Segment.valid() && bridgeName.MatchString(q.Guest.Network) {
			// A signed refusal with no local hardware details. Older
			// senders still require a matching route and revision.
			return planFacts{NeedsSegment: true, Reasons: []string{"network mapping unavailable"}}, nil
		}
		if err != nil {
			return f, err
		}
		if q.Segment != nil {
			f.Network = &networkRoute{Source: q.Guest.Network, Destination: local, Segment: *q.Segment}
		}
		q.Guest.Network = local
	} else if q.Segment != nil {
		return f, errSegmentType
	}
	// A first placement may have a profile and no authority directory.
	// Planning observes it without creating a directory or taking locks.
	// Still refuse a missing private folder on a state pool (OL-062).
	if err := mos.CheckPrivateFolder(s.Config.StatePoolRoot()); err != nil {
		return f, err
	}
	h := s.hooks()
	proc, netdir := s.root(h.proc, "/proc"), s.root(h.net, "/sys/class/net")
	on, err := s.maintenance()
	t := migration.Target{ID: s.NodeID(), AcceptingWorkloads: err == nil && !on, Names: []string{}, MACs: []string{}, Networks: []string{}, CPU: nil}
	t.MOS, _ = mos.ReadRelease(s.Config.MOSReleasePath)
	t.Architecture = runtime.GOARCH
	t.Pool = s.Config.LogPool
	pin, err := s.localPin(q.Kind)
	if err != nil {
		return f, err
	}
	required := q.ProtectedLXC || q.ProtectedCompose
	if err := s.destinationProtection(ctx, pin, required); err != nil {
		return f, err
	}
	if err := s.recordedProtection(q.Guest.ID, q.Kind, required); err != nil {
		return f, errDestinationProtection
	}
	f.ProtectedLXC, f.ProtectedCompose = q.ProtectedLXC, q.ProtectedCompose
	if pin != nil {
		t.Pool = pin.Name
	}
	if pool := s.storagePath(pin); pool != "" {
		if ok, _ := mos.IsExt4Mount(s.Config.MountInfoPath, pool); ok {
			t.Mounted, t.Filesystem = true, "ext4"
			if space, err := mos.Space(pool); err == nil {
				t.Space = space.Available
			}
			if h.space > 0 {
				t.Space = h.space
			}
		}
	}
	if raw, err := readSmall(filepath.Join(proc, "meminfo"), 1<<20); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if fs := strings.Fields(line); len(fs) >= 2 && fs[0] == "MemAvailable:" {
				kb, _ := strconv.ParseUint(fs[1], 10, 64)
				t.Memory = kb * 1024
			}
		}
	}
	if raw, err := readSmall(filepath.Join(proc, "cpuinfo"), 8<<20); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if k, v, ok := strings.Cut(line, ":"); ok && (strings.TrimSpace(k) == "flags" || strings.TrimSpace(k) == "Features") {
				t.CPU = strings.Fields(v)
				break
			}
		}
	}
	if entries, err := os.ReadDir(netdir); err == nil {
		for _, e := range entries {
			t.Networks = append(t.Networks, e.Name())
			if raw, err := readSmall(filepath.Join(netdir, e.Name(), "address"), int64(os.Getpagesize())); err == nil {
				if v := strings.TrimSpace(string(raw)); validMAC(v) {
					t.MACs = append(t.MACs, v)
				}
			}
		}
	}
	// A copy prepared here with this source is the workload itself, not a
	// clash: the source asked for it, or this server moved it there (the
	// peers placement accepts, addPlacement). A copy prepared with other
	// servers only is refused by placement; say so (OL-079).
	ps, err := s.profiles()
	if err != nil {
		return f, err
	}
	for _, p := range ps {
		if p.Kind != q.Kind || p.Name != q.Name || s.ledger().MayStart(p.ID) {
			continue
		}
		allowed := slices.Contains(p.Peers, actor)
		if !allowed && p.ID == q.Guest.ID {
			if permit, ok := s.pendingReturn(p, actor); ok {
				allowed, f.ReturnRevision = true, approvalProof(permit.revision)
			}
		}
		switch {
		case allowed:
			if p.ID == q.Guest.ID && (p.ProtectedLXC || p.ProtectedCompose) && !required {
				return f, errDestinationProtection
			}
			if p.ID == q.Guest.ID && !sameStorage(p.Storage, pin) {
				f.StorageIssue = true
			}
			if q.Kind == "lxc" && p.ID == q.Guest.ID && !canPrepareNetwork(p, q.Guest.Network, q.Segment) {
				f.NetworkConflict = true
			}
			f.Prepared = true
			// The move check compares the source's saved figures with the
			// ones saved here and refuses a higher one. Say so now. Whole
			// MiB on both sides, so a figure never reads as higher only
			// because the plan rounds it up.
			if m, a, e := ceilingMiB(p.Guest.Memory), ceilingMiB(p.Guest.Archive), ceilingMiB(p.Guest.Expanded); p.ID == q.Guest.ID {
				if ceilingMiB(q.Guest.Memory) > m || ceilingMiB(q.Guest.Archive) > a || ceilingMiB(q.Guest.Expanded) > e {
					f.SavedLower = &savedLower{m, a, e}
				} else {
					f.SavedCovers = &savedLower{m, a, e}
				}
			}
		case q.Kind == "lxc" || p.ID == q.Guest.ID:
			// An LXC name has one identity here (localPlacement); a Compose
			// profile is matched by the workload's identity.
			f.OtherSource = true
		}
	}
	snapshot := s.readInventory(ctx)
	if snapshot.Status != "ok" {
		t.Names = nil // unknown: the placement check then refuses, as it would for a move
	} else {
		for _, w := range snapshot.Items {
			if w.Kind == q.Kind && !(f.Prepared && w.Name == q.Name) {
				t.Names = append(t.Names, w.Name)
			}
		}
	}
	if err := s.reserveOthers("", &t, true); err != nil {
		return f, err
	}
	if f.Prepared {
		t.Names = removeAll(t.Names, q.Name)
	}
	if q.Kind == "lxc" {
		base, err := s.nativeLXCBase(ctx)
		if err != nil || s.checkDirectory(base, pin, nil) != nil {
			f.StorageIssue = true
			t.MACs = nil // unknown: the placement check then refuses
		} else {
			entries, _ := os.ReadDir(base)
			for _, e := range entries {
				if f.Prepared && e.Name() == q.Name {
					continue
				}
				raw, err := readSmall(filepath.Join(base, e.Name(), "config"), 1<<20)
				if err != nil {
					continue
				}
				for _, m := range hwaddr.FindAllStringSubmatch(string(raw), -1) {
					t.MACs = append(t.MACs, m[1])
				}
			}
		}
	} else if !f.Prepared {
		p := composePlacement{ID: composeID(actor, q.Name), Name: q.Name, Spec: q.Spec, ProtectedCompose: q.ProtectedCompose}
		if id(q.Guest.ID) {
			// A project moved before keeps its first identity (OL-080).
			p.ID = q.Guest.ID
		}
		if _, err := s.planCompose(ctx, p, "destination", "", "", false); err != nil {
			f.Compose = strings.TrimSpace(err.Error())
		}
	}
	// The same check the move makes, on the same facts (transfer in move.go
	// uses this server's own release for both sides as well). The move reads
	// the published ports from the definition registered here; the plan comes
	// before that and reads them from the definition the source sent.
	if q.Kind == "compose" {
		t.Published, t.Listening = publishedOf(q.Spec), listeningV4(proc)
	}
	result := migration.Evaluate(migration.Request{SourceID: actor, SourceMOS: t.MOS, Guest: q.Guest, Target: t, Name: q.Name, MAC: q.Guest.MAC})
	f.Reasons = result.Reasons
	f.MOS, f.Architecture, f.Pool, f.Memory, f.Space = t.MOS, t.Architecture, t.Pool, t.Memory, t.Space
	f.PortsInUse = []string{}
	used := listening(proc)
	for _, want := range q.Ports {
		for _, have := range used {
			if want == have {
				f.PortsInUse = append(f.PortsInUse, want)
				break
			}
		}
	}
	f.Tags = ReadTags(s.Config.StateDir)
	f.StoppedLXC = true
	if !f.StorageIssue {
		f.MappingRevision = s.mappingRevision(q.Kind, q.Guest.Network)
	}
	return f, nil
}

var hwaddr = regexp.MustCompile(`(?m)^\s*lxc\.net\.\d+\.hwaddr\s*=\s*(\S+)`)

func removeAll(list []string, v string) []string {
	out := list[:0]
	for _, x := range list {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

func (s *Service) receivePlanFacts(actor string, w http.ResponseWriter, r *http.Request) {
	var q planAsk
	if err := decode(http.MaxBytesReader(w, r.Body, 131072), &q); err != nil || !networkRequest(r, q.Segment, q.ProtectedLXC || q.ProtectedCompose) {
		write(w, nil, errors.New("invalid plan request"))
		return
	}
	f, err := s.planFacts(r.Context(), actor, q)
	write(w, f, err)
}

// --- the plan ------------------------------------------------------------------

// makePlan reads what a move of one workload needs, asks the destination for
// its facts, and lists every check with its outcome. It changes nothing.
func (s *Service) makePlan(ctx context.Context, q Command) (MovePlan, error) {
	return s.inspectPlan(ctx, q, nil)
}

// A second read checks the approved destination and budgets, without
// asking other nodes for suggestions or increasing a confirmed figure.
func (s *Service) inspectPlan(ctx context.Context, q Command, approved *Command) (MovePlan, error) {
	p := MovePlan{Kind: q.Kind, Name: q.Name, Destination: q.Destination, BindDirectory: q.DataRoot, Ties: []Tie{}, Checks: []Check{},
		SourcePool: s.Config.LogPool, OnSource: []string{}, OnDestination: []string{},
		Stop: "The workload stops on this server while its data is copied, and starts on the destination after the copy is checked."}
	if _, _, err := s.client(q.Destination); err != nil {
		return p, err
	}
	guest := migration.Guest{ID: sourceWorkload(s.NodeID(), q.Name), Kind: q.Kind, Name: q.Name, Architecture: runtime.GOARCH,
		RequiredCPU: []string{}, Features: []string{}}
	ask := planAsk{Kind: q.Kind, Name: q.Name}
	var roots []string
	var configured uint64
	var lxcConfig []byte
	// Saved figures win (D-083): a workload prepared here before moves with
	// the budgets saved then, so the destination is asked with those.
	saved, err := s.savedProfile(q.Kind, q.Name)
	if err != nil {
		return p, err
	}
	if q.Kind == "lxc" {
		guest.Backing, guest.Privileged = "directory", true
		base, err := s.nativeLXCBase(ctx)
		if err != nil {
			return p, err
		}
		pin, err := s.localPin("lxc")
		if err != nil {
			return p, err
		}
		if pin != nil {
			p.SourcePool = pin.Name
		}
		if err = s.checkDirectory(base, pin, saved); err != nil {
			p.Blocked = err.Error()
			return p, nil
		}
		if saved != nil && !sameStorage(saved.Storage, pin) {
			p.Blocked = errStorageChanged.Error()
			return p, nil
		}
		ask.ProtectedLXC, err = s.transferProtection(ctx, pin)
		if err != nil || saved != nil && saved.ProtectedLXC && !ask.ProtectedLXC {
			p.Blocked = errSourceProtection.Error()
			return p, nil
		}
		if saved != nil {
			if err = s.recordedProtection(saved.ID, q.Kind, ask.ProtectedLXC); err != nil {
				p.Blocked = err.Error()
				return p, nil
			}
		}
		config, err := readSmall(filepath.Join(base, q.Name, "config"), 1<<20)
		if err != nil {
			return p, errors.New("the container's configuration could not be read")
		}
		lxcConfig = config
		p.proof.definition = definitionHash(config)
		p.proof.autostart = lxcAutoStart.Match(config)
		p.proof.backups = s.Write.LXCBackups(ctx, q.Name)
		if count, ok := p.proof.backups.Listed(); ok {
			p.ListedBackups = &count
		}
		facts := lxcTies(config)
		p.Ties = append(p.Ties, facts.ties...)
		if tie, ok := snapshotTie(filepath.Join(base, q.Name)); ok {
			p.Ties = append(p.Ties, tie)
		}
		guest.Network, guest.MAC, configured = facts.network, facts.address, facts.memory
		ask.Segment, err = s.sourceSegment(guest.Network, facts.mode)
		if err != nil {
			p.Blocked = err.Error()
			return p, nil
		}
		if saved != nil && !canPrepareNetwork(*saved, guest.Network, ask.Segment) {
			p.Blocked = errProfileNetwork.Error()
			return p, nil
		}
		roots = []string{filepath.Join(base, q.Name, "rootfs")}
		p.OnSource = []string{"a start check (hook) in the container's configuration", "a move record in the plugin's folder on the pool"}
		p.OnDestination = []string{"an empty container folder named " + q.Name + " with its prepared configuration", "after the move: the container's data; it starts there"}
	} else {
		guest.ID = composeID(s.NodeID(), q.Name)
		ask.ProtectedCompose, err = s.transferProtection(ctx, nil)
		if err != nil || saved != nil && saved.ProtectedCompose && !ask.ProtectedCompose {
			p.Blocked = errSourceProtection.Error()
			return p, nil
		}
		if saved != nil {
			if err := s.recordedProtection(saved.ID, q.Kind, ask.ProtectedCompose); err != nil {
				p.Blocked = err.Error()
				return p, nil
			}
			// A project prepared here before has its saved identity: its
			// permission mount names it, and after a move it is not this
			// server's own. Its saved data folder is filled in (OL-080).
			guest.ID = saved.ID
			if q.DataRoot == "" {
				q.DataRoot = s.savedDataRoot(*saved)
				p.BindDirectory = q.DataRoot
			}
		}
		guest.Network = "lo"
		p.OnSource = []string{"the project redeployed with a read-only permission file (it is briefly unavailable)", "a move record in the plugin's folder on the pool"}
		p.OnDestination = []string{"a stopped copy of the project registered in MOS", "after the move: the project's data and volumes; it starts there"}
		digest, running, err := s.stackDigest(ctx, q.Name)
		p.proof.definition = digest
		switch {
		case err != nil:
			p.Ties = append(p.Ties, Tie{"setting", "the project could not be read from MOS (" + err.Error() + ")", "check the project in MOS and plan again", true})
		case !running:
			p.Ties = append(p.Ties, Tie{"setting", "the project is not running", "start it in MOS; preparation reads it while it runs", true})
		default:
			// Only the read-only first plan may suggest a folder. Preparation
			// takes the explicit path returned by the confirmation page.
			discover := saved == nil && q.DataRoot == ""
			files, err := s.planCompose(ctx, composePlacement{ID: guest.ID, Name: q.Name, ProtectedCompose: ask.ProtectedCompose}, "source", q.DataRoot, digest, discover)
			if err != nil {
				p.Ties = append(p.Ties, bindFolderTie(err.Error(), q.DataRoot))
				break
			}
			guest.VolumeMappingsVerified = true
			ask.Spec = files.Spec
			var spec struct {
				Services map[string]struct {
					Ports []struct {
						Published any    `json:"published"`
						Protocol  string `json:"protocol"`
					} `json:"ports"`
					Volumes []struct {
						Type string `json:"type"`
					} `json:"volumes"`
				} `json:"services"`
				Volumes []string `json:"volumes"`
			}
			_ = json.Unmarshal(files.Spec, &spec)
			// The bind data folder counts when the project has bind folders:
			// the one named, suggested or saved after a move.
			binds := false
			for _, svc := range spec.Services {
				for _, v := range svc.Volumes {
					binds = binds || v.Type == "bind"
				}
			}
			if binds && discover {
				p.BindDirectory = s.savedDataRoot(Profile{Kind: "compose", ID: guest.ID, Data: files.Data})
				if p.BindDirectory == "" {
					return p, errors.New("the detected bind folder is outside the allowed pool data directories")
				}
			}
			if binds && files.Data != "" {
				roots = append(roots, files.Data)
			}
			for _, key := range spec.Volumes {
				path, err := s.composeVolume(ctx, q.Name, key)
				if err != nil {
					p.Blocked = errComposeStorage.Error()
					return p, nil
				}
				roots = append(roots, path)
			}
			for _, svc := range spec.Services {
				for _, port := range svc.Ports {
					proto := port.Protocol
					if proto == "" {
						proto = "tcp"
					}
					p.portsWanted = append(p.portsWanted, fmt.Sprintf("%s/%v", proto, port.Published))
				}
			}
			if len(spec.Volumes) == 0 && !binds {
				zero := uint64(0)
				p.SizeMiB = &zero
			}
		}
	}
	p.MemoryMiB, p.MemoryFrom, p.MemoryQuestion = s.memoryFor(ctx, q.Kind, q.Name, configured)
	if len(roots) > 0 {
		if size, err := s.sizeOf(ctx, roots); err == nil {
			p.SizeMiB = size
		}
	}
	if p.SizeMiB != nil {
		a, e := withMargin(*p.SizeMiB), withMargin(*p.SizeMiB)
		p.ArchiveMiB, p.ExpandedMiB = &a, &e
	}
	if saved != nil {
		p.useSaved(*saved)
		guest.ID = saved.ID
		if q.Kind == "lxc" {
			if tie, ok := templateTie(lxcConfig, saved.Template); ok {
				p.Ties = append(p.Ties, tie)
			}
		}
	}
	if approved != nil {
		memory := approved.Memory
		if p.MemoryFrom == "measured" {
			memory = withMargin(memory) // measured use already includes a margin
		}
		if p.SizeMiB == nil || *p.SizeMiB > approved.Archive || *p.SizeMiB > approved.Expanded ||
			(p.Saved == nil && p.MemoryMiB != nil && *p.MemoryMiB > memory) {
			return p, errPlanChanged
		}
		p.MemoryMiB, p.ArchiveMiB, p.ExpandedMiB = &approved.Memory, &approved.Archive, &approved.Expanded
	}
	if p.MemoryMiB != nil {
		guest.Memory = *p.MemoryMiB << 20
	}
	if p.ArchiveMiB != nil {
		guest.Archive, guest.Expanded = *p.ArchiveMiB<<20, *p.ExpandedMiB<<20
	}
	slices.Sort(p.portsWanted)
	ask.Guest, ask.Ports = guest, p.portsWanted
	var facts planFacts
	err = s.rpc(ctx, q.Destination, "plan-facts", ask, &facts)
	if errors.Is(err, errOldPlanner) {
		p.OldDestination = true
		p.Blocked = errOldPlanner.Error()
		return p, nil
	}
	if err != nil {
		p.Blocked = "the destination could not be asked: " + err.Error()
		return p, nil
	}
	if err = networkAnswer(ask, facts); err != nil {
		if errors.Is(err, errSegmentMissing) && ask.Segment != nil && ask.Segment.valid() {
			p.HostNeeds = &hostNeeds{Network: true, Segment: ask.Segment}
		}
		p.Blocked = err.Error()
		return p, nil
	}
	p.Network = facts.Network
	p.DestinationPool = facts.Pool
	p.Checks = planChecks(facts.Reasons, facts, p)
	if ask.ProtectedLXC {
		p.Checks = append(p.Checks, Check{What: "Both servers verified active LUKS2 storage for the container, transfer files and plugin state", OK: true})
	}
	if ask.ProtectedCompose {
		p.Checks = append(p.Checks, Check{What: "Both servers verified active LUKS2 on the Compose pool and plugin state", OK: true})
	}
	p.HostNeeds = destinationNeeds(p, facts)
	rules, err := s.rules()
	if err != nil {
		p.Blocked = err.Error()
		return p, nil
	}
	rule, hasRule := rules[q.Kind+"/"+q.Name]
	if hasRule {
		var tags []string
		if facts.Tags != nil {
			tags = cleanReceived(facts.Tags)
		}
		why := unmet(rule, tags)
		detail := ruleWords(rule)
		if why != "" {
			detail += ": " + why
		}
		p.Checks = append(p.Checks, Check{What: "The destination meets the workload's placement rule", OK: why == "", Detail: detail})
	}
	taken := []string{}
	for _, r := range facts.Reasons {
		if rest, ok := strings.CutPrefix(r, migration.PortInUse); ok {
			taken = strings.Split(rest, ", ")
		}
	}
	for _, port := range facts.PortsInUse {
		// A port the destination's check refuses is a failed check already;
		// the others may collide or not (D-091).
		if slices.Contains(p.portsWanted, port) && !slices.Contains(taken, port) {
			p.Ties = append(p.Ties, Tie{"local", "published port " + port + ", already in use on the destination",
				"free the port on the destination, or change the project's port; a move made before that can stop at the start on the destination, and the project is then not complete on any server until the port is free and Resume interrupted move is chosen", false})
		}
	}
	p.Ready = p.HostNeeds == nil && p.Blocked == "" && p.MemoryMiB != nil && p.ArchiveMiB != nil
	for _, t := range p.Ties {
		p.Ready = p.Ready && !t.Refused
	}
	for _, c := range p.Checks {
		p.Ready = p.Ready && c.OK
	}
	needsMemory := p.MemoryMiB == nil && len(facts.Reasons) == 1 && facts.Reasons[0] == "insufficient or unknown available memory"
	if (len(facts.Reasons) == 0 || needsMemory) && facts.MappingRevision != "" {
		source := s.mappingRevision(q.Kind, guest.Network)
		if source != "" {
			p.proof.workload, p.proof.network = guest.ID, guest.Network
			p.proof.stoppedLXC = facts.StoppedLXC
			p.proof.protectedStorage = ask.ProtectedLXC || ask.ProtectedCompose
			p.proof.source, p.proof.destination = source, facts.MappingRevision
			if q.Kind == "compose" {
				p.proof.composeSpec = definitionHash(ask.Spec)
			}
			p.proof.mapping = stablePlanHash(source, roots, saved, rule, ask, facts)
		}
	}
	if approved == nil {
		p.Suggestion = s.suggest(ctx, q, ask, p, facts)
	}
	return p, nil
}

// planChecks lists the destination checks that preparation and the placement
// check make, each with its outcome, from the placement check's own reasons.
// cleanPorts keeps of a received list of ports only what has a port's form.
func cleanPorts(list string) string {
	keep, more := []string{}, false
	for _, port := range strings.Split(list, ", ") {
		if !portPattern.MatchString(port) {
			continue
		}
		if len(keep) == 16 {
			more = true
			break
		}
		keep = append(keep, port)
	}
	switch {
	case len(keep) == 0:
		return "a published port is"
	case more:
		return strings.Join(keep, ", ") + " and more are"
	case len(keep) > 1:
		return strings.Join(keep, ", ") + " are"
	}
	return keep[0] + " is"
}

func planChecks(reasons []string, f planFacts, p MovePlan) []Check {
	// A signed refusal from a newer peer must never turn into a green
	// plan or a recommendation just because it has no local wording yet.
	explained := make(map[string]bool)
	has := func(texts ...string) bool {
		found := false
		for _, r := range reasons {
			for _, t := range texts {
				if r == t {
					found, explained[r] = true, true
				}
			}
		}
		return found
	}
	mibOf := func(v *uint64) string {
		if v == nil {
			return "not known yet"
		}
		return fmt.Sprintf("%d MiB", *v)
	}
	d := f
	space := Check{What: "Enough pool space on the destination for the archive and the unpacked data", OK: !has("insufficient or unknown staging space"),
		Detail: fmt.Sprintf("needs %s plus %s, %d MiB available", mibOf(p.ArchiveMiB), mibOf(p.ExpandedMiB), d.Space>>20)}
	if p.ArchiveMiB == nil || p.ExpandedMiB == nil {
		// Nothing to compare yet: say so, rather than a failed comparison.
		space = Check{What: space.What, Unknown: true,
			Detail: fmt.Sprintf("the size of the workload's data is not known yet, so it cannot be compared; %d MiB available", d.Space>>20)}
	}
	memory := Check{What: "Enough free memory on the destination", OK: !has("insufficient or unknown available memory"),
		Detail: fmt.Sprintf("needs %s, %d MiB available", mibOf(p.MemoryMiB), d.Memory>>20)}
	if p.MemoryMiB == nil {
		memory.OK, memory.Unknown, memory.MemoryAvailableMiB = false, true, d.Memory>>20
	}
	checks := []Check{
		{What: "The destination accepts workloads (not in maintenance)", OK: !has("destination availability unconfirmed or in maintenance")},
		{What: "Both servers run a supported MOS version", OK: !has("unsupported or unknown MOS release"), Detail: d.MOS},
		{What: "Same processor type", OK: !has("architecture mismatch or unknown", "CPU capability inventory incomplete", "required CPU feature unavailable"), Detail: d.Architecture},
		{What: "The destination's pool is mounted (ext4)", OK: !has("mounted ext4 destination pool required"), Detail: d.Pool},
		memory,
		space,
		{What: "The name is free on the destination", OK: !has("unknown or conflicting workload name"), Detail: p.Name},
	}
	if p.Kind == "lxc" {
		if f.StorageIssue {
			checks = append(checks, Check{What: "The native LXC folder is on the approved destination pool", Detail: errStorageNeeded.Error()})
		}
		networkCheck := Check{What: "The network bridge or parent interface exists on the destination", OK: !has("network mapping unavailable")}
		if route := f.Network; route != nil {
			networkCheck.What = "Both approved bridges match the network label, MTU and VLAN"
			vlan := "untagged"
			if route.Segment.VLAN > 0 {
				vlan = fmt.Sprintf("VLAN %d", route.Segment.VLAN)
			}
			networkCheck.Detail = fmt.Sprintf("%s → %s · %s · MTU %d · %s", route.Source, route.Destination, route.Segment.Label, route.Segment.MTU, vlan)
		}
		if f.NetworkConflict {
			networkCheck = Check{What: "The network agrees with the saved destination profile", Detail: errProfileNetwork.Error()}
		}
		checks = append(checks,
			networkCheck,
			Check{What: "The container's fixed MAC address is free on the destination", OK: !has("destination requires a validated, conflict-free pinned MAC")})
	} else {
		if has("network mapping unavailable") {
			checks = append(checks, Check{What: "The destination confirms its local network", Detail: "Check the loopback interface and the network inventory on the destination"})
		}
		detail := strings.TrimSpace(strings.TrimPrefix(f.Compose, "Compose mapping: "))
		if f.Prepared {
			detail = "already prepared"
		}
		checks = append(checks, Check{What: "The images (by digest) are on the destination, and its data folders are free",
			OK: f.Compose == "" && !has("Compose volume and bind mappings require verification"), Detail: detail})
	}
	for _, r := range reasons {
		if rest, ok := strings.CutPrefix(r, migration.PortInUse); ok {
			explained[r] = true
			checks = append(checks, Check{What: "The ports the project publishes are free on the destination",
				Detail: cleanPorts(rest) + " in use there; free the port on the destination, or change the project's port"})
		}
	}
	if f.OtherSource {
		checks = append(checks, Check{What: "The destination accepts this workload from this server",
			Detail: "the destination has a saved profile with other servers. Review a direct return on the destination under Manage → Moves, or move it back the way it came, one server at a time"})
	}
	if l := f.SavedLower; l != nil {
		checks = append(checks, Check{What: "The destination's saved limits for this workload cover this move",
			Detail: fmt.Sprintf("the destination saved %d MiB memory, %d MiB archive and %d MiB unpacked data when it prepared this workload; this move asks for %s, %s and %s. "+
				"Raise the lower ones on the destination (%s), then plan again",
				l.MemoryMiB, l.ArchiveMiB, l.ExpandedMiB, mibOf(p.MemoryMiB), mibOf(p.ArchiveMiB), mibOf(p.ExpandedMiB), increaseLimits)})
	} else if l := f.SavedCovers; l != nil && p.MemoryMiB != nil && p.ArchiveMiB != nil && p.ExpandedMiB != nil {
		// The same comparison, passed: a ready plan shows that it was made.
		checks = append(checks, Check{What: "The destination's saved limits for this workload cover this move", OK: true,
			Detail: fmt.Sprintf("the destination saved %d MiB memory, %d MiB archive and %d MiB unpacked data when it prepared this workload; this move asks for %s, %s and %s",
				l.MemoryMiB, l.ArchiveMiB, l.ExpandedMiB, mibOf(p.MemoryMiB), mibOf(p.ArchiveMiB), mibOf(p.ExpandedMiB))})
	}
	if has("distinct node identities and a workload UUID required") {
		checks = append(checks, Check{What: "Two different servers"})
	}
	for _, reason := range reasons {
		if !explained[reason] {
			checks = append(checks, Check{What: "The destination accepted every placement requirement", Detail: "The destination reported an additional refusal. Check both plugin versions and review the workload on the destination"})
			break
		}
	}
	return checks
}

func (s *Service) steps(review *planProof) moveSteps {
	if h := s.hooks(); h.steps != nil {
		return *h.steps
	}
	return moveSteps{
		prepare: func(ctx context.Context, q Command, progress func(int, string) error) error {
			if q.Kind == "lxc" {
				return s.prepareLXC(ctx, q, progress)
			}
			return s.prepareCompose(ctx, q, progress)
		},
		check: func(ctx context.Context, q Command, txn string) (string, error) { return s.preview(ctx, q, txn, nil) },
		move: func(ctx context.Context, workload, destination, txn string, progress func(int, string) error) error {
			expected := moveExpectation{}
			if review != nil {
				expected.state = review.state
				expected.review = review
			}
			return s.moveFor(ctx, workload, destination, txn, expected, progress)
		},
	}
}

// autoMove runs preparation, the placement check and the move in one task. It
// stops at the first refusal with that refusal and one plain sentence on where
// the workload is, and never retries around a refusal.
func (s *Service) autoMove(ctx context.Context, q Command, txn string, progress func(int, string) error) error {
	steps := s.steps(q.review)
	scaled := func(n, lo, hi int) func(int, string) error {
		return func(pct int, msg string) error {
			return progress(lo+(hi-lo)*min(max(pct, 0), 100)/100, fmt.Sprintf("Step %d of 3: %s", n, msg))
		}
	}
	// Saved figures win (D-083): whatever the page sent, a workload that
	// already has a move profile here is prepared with its saved budgets,
	// so preparation compares like with like. Without one, nothing changes.
	saved, err := s.savedProfile(q.Kind, q.Name)
	if err != nil {
		return err
	}
	step := fmt.Sprintf("Step 1 of 3: preparing %s for a move to %s", q.Name, q.Destination)
	if saved != nil {
		if q.review != nil && (q.Memory != ceilingMiB(saved.Guest.Memory) || q.Archive != ceilingMiB(saved.Guest.Archive) || q.Expanded != ceilingMiB(saved.Guest.Expanded)) {
			return errPlanChanged
		}
		q.Memory, q.Archive, q.Expanded = ceilingMiB(saved.Guest.Memory), ceilingMiB(saved.Guest.Archive), ceilingMiB(saved.Guest.Expanded)
		step += fmt.Sprintf(", with the figures saved on this server when it was first prepared (%d MiB memory, %d MiB archive, %d MiB unpacked data)", q.Memory, q.Archive, q.Expanded)
	}
	prep := q
	prep.Operation = "prepare-" + q.Kind
	if err := progress(12, step); err != nil {
		return err
	}
	if err := steps.prepare(ctx, prep, scaled(1, 12, 30)); err != nil {
		return fmt.Errorf("preparation refused: %w. Nothing was moved. Check the workload in MOS on both servers before trying again", err)
	}
	initial := sourceWorkload(s.NodeID(), q.Name)
	if q.Kind == "compose" {
		initial = composeID(s.NodeID(), q.Name)
	}
	workload, err := s.placementID(q.Kind, q.Name, initial)
	if err != nil {
		return err
	}
	if err := progress(32, "Step 2 of 3: checking the move on both servers"); err != nil {
		return err
	}
	check := Command{Node: q.Node, Operation: "preview", Workload: workload, Destination: q.Destination}
	message, err := steps.check(ctx, check, txn)
	if err != nil {
		return fmt.Errorf("the move check refused: %w. Preparation finished. The transfer did not start. Check the workload in MOS on the source", err)
	}
	if err := progress(40, "Step 2 of 3: "+message); err != nil {
		return err
	}
	if err := steps.move(ctx, workload, q.Destination, txn, scaled(3, 42, 99)); err != nil {
		return s.moveFailure(workload, q.Destination, err)
	}
	return nil
}

// An ownership decision is not a live observation of either workload.
// A refusal while stopping can leave the source process running.
func (s *Service) moveFailure(workload, destination string, cause error) error {
	phase, g, readErr := s.ledger().Observation(workload)
	const resume = "Check both servers, correct the reported problem and choose Resume interrupted move on the source under Manage → Moves"
	detail := "Ownership could not be confirmed for this transfer. Do not start either copy. Check the ownership records and both servers"
	switch {
	case readErr != nil:
	case phase == "owner":
		detail = "The source still holds ownership. Check the workload in MOS before trying again"
	case g.Source != s.NodeID() || g.Destination != destination:
	case phase == "fencing":
		detail = "New starts are blocked on the source. Its running copy may still be active. " + resume
	case phase == "fenced":
		detail = "The source confirmed the stop and blocks new starts. It has not handed over ownership. " + resume
	case phase == "relinquished" && g.KeepStopped:
		detail = "The source gave up ownership. Installation without starting is unconfirmed. " + resume
	case phase == "relinquished":
		detail = "The source gave up ownership. Destination activation is unconfirmed and the workload may already be running there. " + resume
	case migration.TransferComplete(phase) && g.KeepStopped:
		detail = "The destination previously confirmed installation without starting. Check its current state there"
	case migration.TransferComplete(phase):
		detail = "The destination previously confirmed activation. Check the workload there before doing anything else"
	}
	return fmt.Errorf("the move stopped: %w. %s", cause, detail)
}

// validPlan checks a plan or automatic move request.
func validPlan(q Command) bool {
	ok := (q.Kind == "lxc" || q.Kind == "compose") && inventory.ValidAction(q.Kind, q.Name, "start") &&
		id(q.Destination) && q.Destination != q.Node && q.TargetName == "" && len(q.DataRoot) <= 4096
	if q.Operation == "auto-move" {
		ok = ok && [3]bool{q.Memory > 0, q.Archive > 0, q.Expanded > 0} == [3]bool{true, true, true} &&
			q.Memory <= 1<<30 && q.Archive <= 1<<30 && q.Expanded <= 1<<30
	}
	return ok
}
