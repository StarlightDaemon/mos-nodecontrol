package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

type lxcPlacement struct {
	ProtectedLXC    bool            `json:"protected_lxc,omitempty"`
	Segment         *networkSegment `json:"network_segment,omitempty"`
	MappingRevision string          `json:"mapping_revision,omitempty"`
	review          *planProof
	SourceName      string            `json:"source_name"`
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Memory          uint64            `json:"memory_mib"`
	Archive         uint64            `json:"archive_mib"`
	Expanded        uint64            `json:"expanded_mib"`
	Fields          map[string]string `json:"fields"`
}

func (p lxcPlacement) valid() bool {
	return id(p.ID) && inventory.ValidAction("lxc", p.Name, "start") && p.Memory > 0 && p.Archive > 0 && p.Expanded > 0 && p.Memory <= 1<<30 && p.Archive <= 1<<30 && p.Expanded <= 1<<30
}
func sourceWorkload(node, name string) string {
	return uuid.NewSHA1(uuid.MustParse(node), []byte("lxc/"+name)).String()
}
func (s *Service) localPlacement(ctx context.Context, side, peer string, p lxcPlacement) (lxcPlacement, error) {
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if err := s.writeAuthority(ctx, peer); err != nil {
		return p, err
	}
	if side == "destination" {
		if on, err := s.maintenance(); err != nil || on {
			return p, errors.New("destination is unavailable or in maintenance")
		}
	}
	if !p.valid() {
		return p, errors.New("provide positive memory and storage budgets in MiB")
	}
	ps, err := s.profiles()
	if err != nil {
		return p, err
	}
	for _, existing := range ps {
		if existing.Name == p.Name && existing.Kind == "lxc" && existing.ID != p.ID {
			return p, fmt.Errorf("the %s server already has a move profile for another LXC container named %s (workload ID %s), so it does not take this one, and nothing was prepared for this move there", side, p.Name, existing.ID)
		}
	}
	var route string
	if side == "destination" {
		route, err = s.incomingRoute(ctx, p.ID, p.Name, "lxc", peer)
		if err != nil {
			return p, err
		}
		if err := s.resolvePlacement(&p, ps); err != nil {
			return p, err
		}
	}
	pin, err := s.localPin("lxc")
	if err != nil {
		return p, err
	}
	if side == "source" {
		p.ProtectedLXC, err = s.transferProtection(ctx, pin)
		if err != nil || p.review != nil && p.review.protectedStorage != p.ProtectedLXC {
			return p, errSourceProtection
		}
	} else if err := s.destinationProtection(ctx, pin, p.ProtectedLXC); err != nil {
		return p, err
	}
	if err = s.recordedProtection(p.ID, "lxc", p.ProtectedLXC); err != nil {
		return p, err
	}
	for _, saved := range ps {
		if saved.ID == p.ID && saved.ProtectedLXC && !p.ProtectedLXC {
			if side == "source" {
				return p, errSourceProtection
			}
			return p, errDestinationProtection
		}
		if saved.ID == p.ID && !sameStorage(saved.Storage, pin) {
			return p, errStorageChanged
		}
	}
	if pin != nil {
		base, err := s.nativeLXCBase(ctx)
		if err != nil {
			return p, err
		}
		if err = s.checkDirectory(base, pin, nil); err != nil {
			return p, err
		}
	}
	input := map[string]any{"side": side, "name": p.Name, "id": p.ID, "pool": s.storagePath(pin), "state": s.Config.StateDir, "fields": p.Fields}
	if pin != nil {
		input["state_pool"] = s.Config.StatePoolRoot()
	}
	if side == "source" && p.review != nil {
		if p.ID != p.review.workload || p.review.source != s.mappingRevision("lxc", p.review.network) {
			return p, errMappingChanged
		}
		input["reviewed_definition"] = p.review.definition
	}
	b, err := json.Marshal(input)
	if err != nil {
		return p, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := HelperPython(); err != nil {
		return p, err
	}
	cmd := exec.CommandContext(ctx, Python, "-I", "/usr/lib/mos-nodecontrol/provision.py")
	cmd.Stdin = bytes.NewReader(b)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	var log bytes.Buffer
	cmd.Stderr = &log
	out, err := cmd.Output()
	if err != nil {
		return p, fmt.Errorf("prepare LXC: %s", log.String())
	}
	var spec struct {
		Definition, Data, Template string
		Fields                     map[string]string
	}
	if err = json.Unmarshal(out, &spec); err != nil {
		return p, err
	}
	p.Fields = spec.Fields
	if side == "source" {
		p.Segment, err = s.sourceSegment(p.Fields["lxc.net.0.link"], p.Fields["lxc.net.0.type"])
		if err != nil {
			return p, err
		}
	}
	g := migration.Guest{ID: p.ID, Kind: "lxc", Name: p.Name, Architecture: runtime.GOARCH, Backing: "directory", Privileged: true, Memory: p.Memory << 20, Archive: p.Archive << 20, Expanded: p.Expanded << 20, RequiredCPU: []string{}, Features: []string{}, Network: p.Fields["lxc.net.0.link"], MAC: p.Fields["lxc.net.0.hwaddr"]}
	profile := Profile{ID: p.ID, Kind: "lxc", Name: p.Name, Peers: []string{peer}, Definition: spec.Definition, Data: spec.Data, Template: spec.Template, Guest: g}
	profile.Segment = p.Segment
	profile.Storage = pin
	profile.ProtectedLXC = p.ProtectedLXC
	if side == "source" {
		if now, e := s.transferProtection(ctx, pin); e != nil || now != p.ProtectedLXC {
			return p, errSourceProtection
		}
	} else if err = s.destinationProtection(ctx, pin, p.ProtectedLXC); err != nil {
		return p, err
	}
	if err = s.checkStorage(ctx, profile); err != nil {
		return p, err
	}
	if err := s.writeAuthority(ctx, peer); err != nil {
		return p, err
	}
	return p, s.addPlacement(profile, side == "source", route)
}
func (s *Service) prepareLXC(ctx context.Context, q Command, progress func(int, string) error) error {
	if _, _, err := s.client(q.Destination); err != nil {
		return err
	}
	p := lxcPlacement{ID: sourceWorkload(s.NodeID(), q.Name), Name: q.Name, Memory: q.Memory, Archive: q.Archive, Expanded: q.Expanded}
	if q.TargetName != "" && !inventory.ValidAction("lxc", q.TargetName, "start") {
		return errors.New("invalid destination name")
	}
	uid, err := s.placementID("lxc", q.Name, p.ID)
	if err != nil {
		return err
	}
	p.ID = uid
	p.SourceName = q.Name
	if q.review != nil {
		p.review, p.MappingRevision = q.review, q.review.destination
	}
	p, err = s.localPlacement(ctx, "source", q.Destination, p)
	if err != nil {
		return err
	}
	if err = progress(30, "Source mapping checked. Verifying destination storage and network interface."); err != nil {
		return err
	}
	if q.TargetName != "" {
		p.Name = q.TargetName
	}
	var accepted bool
	if err = s.rpc(ctx, q.Destination, "placement", p, &accepted); err != nil {
		// A destination on 0.9.20 or older refuses MOS's comment notes (the
		// container's description and web-UI link) as unknown settings, before
		// it writes anything. Send the placement again without them: the move
		// works as it did, and MOS there shows no description or link.
		bare, had := withoutNotes(p.Fields)
		if p.ProtectedLXC || !had || !strings.Contains(err.Error(), "unsupported portable LXC setting") {
			return err
		}
		p.Fields = bare
		if err = s.rpc(ctx, q.Destination, "placement", p, &accepted); err != nil {
			return err
		}
	}
	if !accepted {
		return errors.New("destination declined registration")
	}
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if err := s.writeAuthority(ctx, q.Destination); err != nil {
		return err
	}
	if err := s.ensureLedgerDir(); err != nil {
		return err
	}
	phase, _, _, err := s.ledger().Status(p.ID)
	if err != nil {
		return err
	}
	if phase == "owner" {
		return nil
	}
	if phase != "" {
		return migration.ErrAuthority
	}
	return s.adopt(ctx, p.ID)
}

// withoutNotes returns fields without MOS's comment notes (keys that start
// with "#"; NOTES in runtime/provision.py), and whether there were any.
func withoutNotes(fields map[string]string) (map[string]string, bool) {
	bare, had := make(map[string]string, len(fields)), false
	for k, v := range fields {
		if strings.HasPrefix(k, "#") {
			had = true
			continue
		}
		bare[k] = v
	}
	return bare, had
}
func (s *Service) receivePlacement(actor string, w http.ResponseWriter, r *http.Request) {
	var p lxcPlacement
	if err := decode(http.MaxBytesReader(w, r.Body, 8192), &p); err != nil || !networkRequest(r, p.Segment, p.ProtectedLXC) || !p.valid() || !inventory.ValidAction("lxc", p.SourceName, "start") {
		write(w, nil, errors.New("invalid source placement"))
		return
	}
	if e := s.verifyOrigin(r.Context(), actor, p.ID, p.SourceName, "lxc", sourceWorkload(actor, p.SourceName)); e != nil {
		write(w, nil, e)
		return
	}
	_, err := s.localPlacement(r.Context(), "destination", actor, p)
	write(w, err == nil, err)
}
