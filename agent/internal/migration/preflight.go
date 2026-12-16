// Package migration evaluates offline move plans. Planning does not change
// a workload or confer execution authority.
package migration

import (
	"errors"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/google/uuid"
)

type Guest struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Kind         string   `json:"kind"`
	Architecture string   `json:"architecture"`
	RequiredCPU  []string `json:"required_cpu"`
	Memory       uint64   `json:"memory_bytes"`
	Archive      uint64   `json:"archive_bytes"`
	Expanded     uint64   `json:"expanded_bytes"`
	Network      string   `json:"network"`
	MAC          string   `json:"mac"`
	// Inventory must explicitly describe privileged, directory-backed LXC,
	// or a fully enumerated Compose project. Omitted facts remain unknown.
	Privileged             bool     `json:"privileged"`
	Backing                string   `json:"backing"`
	Features               []string `json:"features"`
	VolumeMappingsVerified bool     `json:"volume_mappings_verified"`
}
type Target struct {
	ID                 string   `json:"id"`
	MOS                string   `json:"mos"`
	Pool               string   `json:"pool"`
	Filesystem         string   `json:"filesystem"`
	Mounted            bool     `json:"mounted"`
	Architecture       string   `json:"architecture"`
	CPU                []string `json:"cpu"`
	Memory             uint64   `json:"available_memory_bytes"`
	Space              uint64   `json:"available_pool_bytes"`
	AcceptingWorkloads bool     `json:"accepting_workloads"`
	Names              []string `json:"workload_names"`
	MACs               []string `json:"macs"`
	Networks           []string `json:"networks"`
	// Published is what the Compose project publishes on this server, one
	// entry per port: "tcp/<address>/<port>", the address empty for all
	// addresses. Listening is this server's listening IPv4 TCP sockets in
	// the same form. Neither leaves the destination (D-091).
	Published []string `json:"published,omitempty"`
	Listening []string `json:"-"`
}

// PortInUse starts the placement reason for a published port that another
// program on the destination holds; the ports follow it.
const PortInUse = "published port in use on the destination: "

var bindPattern = regexp.MustCompile(`^(tcp|udp)/([0-9A-Fa-f:.]{0,45})/([0-9]{1,5})$`)

// PortsTaken names the published ports ("tcp/<port>") that Docker cannot bind
// while these sockets listen, in the cases where that is certain: TCP, an
// IPv4 listener on the same port, and the listener is on all addresses, or
// the project names all addresses (0.0.0.0), or both name the same address.
// A port published with no address goes to Docker's default address, which
// cannot be read here: only a listener on all addresses is certain to hold
// it. A port published on an IPv6 address, a UDP port and a listener on IPv6
// are not judged: whether those collide depends on socket options that
// cannot be read (D-091).
func PortsTaken(published, listening []string) []string {
	taken := []string{}
	for _, want := range published {
		w := bindPattern.FindStringSubmatch(want)
		if w == nil || w[1] != "tcp" {
			continue
		}
		named, all := w[2] != "", false
		if named {
			a, err := netip.ParseAddr(w[2])
			if err != nil || !a.Is4() {
				continue
			}
			all, w[2] = a.IsUnspecified(), a.String()
		}
		for _, have := range listening {
			h := bindPattern.FindStringSubmatch(have)
			if h == nil || h[1] != "tcp" || h[3] != w[3] {
				continue
			}
			a, err := netip.ParseAddr(h[2])
			if err != nil || !a.Is4() {
				continue
			}
			if a.IsUnspecified() || named && (all || a.String() == w[2]) {
				if name := "tcp/" + w[3]; !slices.Contains(taken, name) {
					taken = append(taken, name)
				}
				break
			}
		}
	}
	return taken
}

type Request struct {
	SourceID  string `json:"source_id"`
	SourceMOS string `json:"source_mos"`
	Guest     Guest  `json:"workload"`
	Target    Target `json:"destination"`
	Name      string `json:"destination_name"`
	MAC       string `json:"destination_mac"`
}
type Result struct {
	Eligible bool     `json:"eligible_for_planning"`
	Reasons  []string `json:"reasons"`
}

var namePattern = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$")

func validID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u != uuid.Nil && id == u.String()
}
func mac(v string) string {
	m, err := net.ParseMAC(v)
	if err != nil || len(m) != 6 || m[0]&1 != 0 || m.String() == "00:00:00:00:00:00" {
		return ""
	}
	return m.String()
}

// Evaluate uses positive evidence for all conditions that affect placement.
// Both archive and extraction space must fit at once on the destination pool.
func Evaluate(q Request) Result {
	g, d := q.Guest, q.Target
	r := Result{Reasons: []string{}}
	require := func(ok bool, reason string) {
		if !ok {
			r.Reasons = append(r.Reasons, reason)
		}
	}
	require(validID(q.SourceID) && validID(d.ID) && q.SourceID != d.ID && validID(g.ID), "distinct node identities and a workload UUID required")
	require(mos.Compatible(q.SourceMOS) && mos.Compatible(d.MOS), "unsupported or unknown MOS release")
	require(g.Architecture != "" && g.Architecture == d.Architecture, "architecture mismatch or unknown")
	require(g.RequiredCPU != nil && d.CPU != nil, "CPU capability inventory incomplete")
	for _, feature := range g.RequiredCPU {
		if feature == "" || !slices.Contains(d.CPU, feature) {
			r.Reasons = append(r.Reasons, "required CPU feature unavailable")
			break
		}
	}
	require(d.AcceptingWorkloads, "destination availability unconfirmed or in maintenance")
	require(d.Mounted && namePattern.MatchString(d.Pool) && d.Filesystem == "ext4", "mounted ext4 destination pool required")
	require(g.Memory > 0 && d.Memory >= g.Memory, "insufficient or unknown available memory")
	require(g.Archive > 0 && g.Expanded > 0 && g.Archive <= d.Space && g.Expanded <= d.Space-g.Archive, "insufficient or unknown staging space")
	require(namePattern.MatchString(g.Name) && namePattern.MatchString(q.Name) && d.Names != nil && !slices.Contains(d.Names, q.Name), "unknown or conflicting workload name")
	require(g.Features != nil && len(g.Features) == 0, "unsupported or unexamined workload features")
	require(g.Network != "" && slices.Contains(d.Networks, g.Network), "network mapping unavailable")
	switch g.Kind {
	case "lxc":
		require(g.Privileged && g.Backing == "directory", "LXC must be privileged and directory-backed")
		selected := mac(q.MAC)
		if q.MAC == "" {
			selected = mac(g.MAC)
		}
		available := selected != "" && d.MACs != nil
		for _, other := range d.MACs {
			if m := mac(other); m == "" || strings.EqualFold(m, selected) {
				available = false
			}
		}
		require(available, "destination requires a validated, conflict-free pinned MAC")
	case "compose":
		require(g.VolumeMappingsVerified, "Compose volume and bind mappings require verification")
		if taken := PortsTaken(d.Published, d.Listening); len(taken) > 0 {
			r.Reasons = append(r.Reasons, PortInUse+strings.Join(taken, ", "))
		}
	default:
		require(false, "unsupported workload kind")
	}
	r.Eligible = len(r.Reasons) == 0
	return r
}

// Evacuation plans in the operator's workload and destination preference order.
// Reservations apply only to this returned plan. Execution must refresh facts.
type Evacuation struct {
	SourceID  string   `json:"source_id"`
	SourceMOS string   `json:"source_mos"`
	Workloads []Guest  `json:"workloads"`
	Targets   []Target `json:"destinations"`
}
type Placement struct {
	Workload    string              `json:"workload"`
	Destination string              `json:"destination,omitempty"`
	Status      string              `json:"status"`
	Refusals    map[string][]string `json:"refusals,omitempty"`
}

// PlacementCapacity reports the approved local mapping and available resources
// after accounting for other prepared guests. Native host details stay local.
type PlacementCapacity struct {
	Name   string `json:"name"`
	MAC    string `json:"mac,omitempty"`
	Memory uint64 `json:"available_memory_bytes"`
	Space  uint64 `json:"available_pool_bytes"`
}

// Reservations belong to one destination in one plan. Always recheck actual
// destination state before moving a workload.
type Reservations struct {
	memory, space uint64
	names, macs   map[string]bool
}

func (r *Reservations) Reserve(g Guest, target PlacementCapacity) error {
	if !namePattern.MatchString(target.Name) || r.names[target.Name] {
		return errors.New("destination name unavailable for this evacuation")
	}
	address := ""
	if g.Kind == "lxc" {
		address = mac(target.MAC)
		if address == "" || r.macs[address] {
			return errors.New("pinned MAC unavailable for this evacuation")
		}
	}
	if g.Memory == 0 || r.memory > target.Memory || g.Memory > target.Memory-r.memory {
		return errors.New("combined evacuation memory exceeds available destination memory")
	}
	free := target.Space - min(r.space, target.Space)
	if g.Archive == 0 || g.Expanded == 0 || g.Archive > free || g.Expanded > free-g.Archive {
		return errors.New("combined archive and expanded data exceed available destination pool space")
	}
	if r.names == nil {
		r.names = make(map[string]bool)
		r.macs = make(map[string]bool)
	}
	r.memory += g.Memory
	r.space += g.Archive + g.Expanded
	r.names[target.Name] = true
	if address != "" {
		r.macs[address] = true
	}
	return nil
}

func PlanEvacuation(q Evacuation) ([]Placement, error) {
	if !validID(q.SourceID) || !mos.Compatible(q.SourceMOS) || len(q.Targets) == 0 || q.Workloads == nil {
		return nil, errors.New("incomplete evacuation input")
	}
	targets := q.Targets
	reservations := make([]Reservations, len(targets))
	ids := map[string]bool{}
	for i := range targets {
		d := &targets[i]
		if !validID(d.ID) || ids[d.ID] || d.ID == q.SourceID {
			return nil, errors.New("invalid or repeated destination")
		}
		ids[d.ID] = true
	}
	ids = map[string]bool{}
	for _, g := range q.Workloads {
		if !validID(g.ID) || ids[g.ID] {
			return nil, errors.New("invalid or repeated workload")
		}
		ids[g.ID] = true
	}
	rows := make([]Placement, 0, len(q.Workloads))
	blocked := false
	for _, g := range q.Workloads {
		row := Placement{Workload: g.ID, Status: "skipped"}
		if !blocked {
			row.Status = "blocked"
			row.Refusals = map[string][]string{}
			for i := range targets {
				d := &targets[i]
				result := Evaluate(Request{SourceID: q.SourceID, SourceMOS: q.SourceMOS, Guest: g, Target: *d, Name: g.Name})
				if !result.Eligible {
					row.Refusals[d.ID] = result.Reasons
					continue
				}
				available := PlacementCapacity{Name: g.Name, MAC: g.MAC, Memory: d.Memory, Space: d.Space}
				if err := reservations[i].Reserve(g, available); err != nil {
					row.Refusals[d.ID] = []string{err.Error()}
					continue
				}
				row.Status = "planned"
				row.Destination = d.ID
				break
			}
			blocked = row.Status == "blocked"
		}
		rows = append(rows, row)
	}
	return rows, nil
}
