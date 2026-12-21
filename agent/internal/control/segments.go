package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"syscall"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

const (
	segmentsFile = "network-segments.json"
	maxSegments  = 64
)

var (
	errSegmentBook     = errors.New("the private network mappings cannot be verified on this server")
	errSegmentChanged  = errors.New("the approved bridge or its uplink changed. Check the network on this server and confirm its mapping again")
	errSegmentMissing  = errors.New("the destination needs an approved bridge for the same network label. Confirm it on that server before moving")
	errSegmentConflict = errors.New("the approved bridges have different MTUs or VLANs. Check both networks before moving")
	errSegmentType     = errors.New("only a single veth connection to a Linux bridge can use a network label")
	errProfileNetwork  = errors.New("the network mapping differs from the saved LXC profile. Check the local bridge and prepare the move again")
)

type segmentBinding struct {
	Revision string         `json:"revision"`
	Name     string         `json:"name"`
	Segment  networkSegment `json:"segment"`
	Identity string         `json:"identity"`
}
type segmentBook struct {
	Version  int              `json:"version"`
	Revision string           `json:"revision"`
	Bindings []segmentBinding `json:"bindings"`
}

// A malformed stored approval must never turn a labelled placement into
// permission to connect by interface name alone.
func (s *Service) segments() (segmentBook, error) {
	var b segmentBook
	err := s.readApproval(segmentsFile, &b)
	if errors.Is(err, os.ErrNotExist) {
		return segmentBook{Version: 1, Bindings: []segmentBinding{}}, nil
	}
	if err != nil || b.Version != 1 || !id(b.Revision) || b.Bindings == nil || len(b.Bindings) > maxSegments {
		return b, errSegmentBook
	}
	names, labels := map[string]bool{}, map[string]bool{}
	for _, entry := range b.Bindings {
		if !id(entry.Revision) || !bridgeName.MatchString(entry.Name) || !entry.Segment.valid() || len(entry.Identity) != 64 || names[entry.Name] || labels[entry.Segment.Label] {
			return b, errSegmentBook
		}
		names[entry.Name], labels[entry.Segment.Label] = true, true
	}
	return b, nil
}

// Only a genuine missing file means that no local choice was saved.
func (s *Service) readApproval(name string, v any) error {
	f, err := os.OpenFile(filepath.Join(s.Config.StateDir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	const limit = 64 << 10
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > limit || st.Mode().Perm()&0077 != 0 ||
		st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("invalid local approval file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return errors.New("cannot read local approval file")
	}
	return decode(bytes.NewReader(data), v)
}

func (b segmentBook) find(name string) (segmentBinding, bool) {
	for _, entry := range b.Bindings {
		if entry.Name == name {
			return entry, true
		}
	}
	return segmentBinding{}, false
}

func (entry segmentBinding) matches(info bridgeInfo) bool {
	return info.Name == entry.Name && info.fingerprint == entry.Identity && entry.Segment.MTU == info.MTU && entry.Segment.VLAN == info.VLAN
}

type bridgeChoice struct {
	bridgeInfo
	Approved *networkSegment `json:"approved,omitempty"`
	Verified bool            `json:"verified"`
	Blocked  string          `json:"blocked,omitempty"`
	Profiles int             `json:"profiles"`
	Pinned   bool            `json:"pinned"`
	Revision string          `json:"revision"`
}

type bridgeChange struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Revision string `json:"revision"`
	Confirm  bool   `json:"confirm"`
	Remove   bool   `json:"remove"`
}

func (s *Service) bridgeChoice(name string, b segmentBook, ps []Profile) bridgeChoice {
	info, err := s.inspectBridge(name)
	row := bridgeChoice{bridgeInfo: info}
	if err != nil {
		row.Blocked = err.Error()
	}
	if saved, ok := b.find(name); ok {
		row.Approved = &saved.Segment
		row.Verified = err == nil && saved.matches(info)
	}
	for _, p := range ps {
		if p.Kind == "lxc" && p.Guest.Network == name {
			row.Profiles++
			row.Pinned = row.Pinned || p.Segment != nil
			if row.Approved == nil && p.Segment != nil {
				// A restored profile can explain which approval must be
				// renewed. It can never authorize the mapping by itself.
				row.Approved = p.Segment
			}
		}
	}
	data, _ := json.Marshal([]any{s.NodeID(), b.Revision, row, info.fingerprint})
	row.Revision = definitionHash(data)
	return row
}

func (s *Service) bridgeChoices() ([]bridgeChoice, error) {
	b, err := s.segments()
	if err != nil {
		return nil, err
	}
	ps, err := s.profiles()
	if err != nil {
		return nil, err
	}
	root := s.root(s.hooks().net, "/sys/class/net")
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, errors.New("cannot read local network interfaces")
	}
	names := map[string]bool{}
	for _, e := range entries {
		if bridgeName.MatchString(e.Name()) && isDirectory(filepath.Join(root, e.Name(), "bridge")) {
			names[e.Name()] = true
		}
	}
	for _, entry := range b.Bindings {
		names[entry.Name] = true
	}
	for _, p := range ps {
		if p.Segment != nil {
			names[p.Guest.Network] = true
		}
	}
	if len(names) > 256 {
		return nil, errors.New("too many local bridges to check safely")
	}
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	rows := make([]bridgeChoice, 0, len(ordered))
	for _, name := range ordered {
		rows = append(rows, s.bridgeChoice(name, b, ps))
	}
	return rows, nil
}

// Called from the sealed local administrator interface with runtimeMu held.
// A change never edits a Linux interface, MOS settings, or a guest. Bind
// each confirmation to the inspected topology and the entire last edit.
func (s *Service) changeBridge(c *bridgeChange) error {
	if c == nil || !c.Confirm || !bridgeName.MatchString(c.Name) || (!c.Remove && !segmentName.MatchString(c.Label)) || (c.Remove && c.Label != "") {
		return errors.New("confirm a bridge and a valid network label")
	}
	b, err := s.segments()
	if err != nil {
		return err
	}
	ps, err := s.profiles()
	if err != nil {
		return err
	}
	row := s.bridgeChoice(c.Name, b, ps)
	if c.Revision != row.Revision {
		return errors.New("the network or approval list changed. Refresh the bridges and review again")
	}
	next := networkSegment{Label: c.Label, MTU: row.MTU, VLAN: row.VLAN}
	if c.Remove && row.Approved == nil {
		return errSegmentMissing
	}
	if !c.Remove && (row.Blocked != "" || !next.valid()) {
		return errSegmentChanged
	}
	for _, p := range ps {
		if p.Kind != "lxc" || p.Guest.Network != c.Name {
			continue
		}
		if p.Segment != nil && (c.Remove || *p.Segment != next) {
			return errors.New("a saved LXC profile requires the existing label, MTU and VLAN on this bridge")
		}
		if p.Segment == nil {
			phase, _, _, err := s.ledger().Inspect(p.ID)
			if err != nil || (phase != "" && phase != "owner" && !migration.TransferComplete(phase)) {
				return errors.New("finish the existing move on this network before assigning labels")
			}
		}
	}
	b.Bindings = slices.DeleteFunc(b.Bindings, func(entry segmentBinding) bool { return entry.Name == c.Name })
	detail := "removed"
	if !c.Remove {
		if len(b.Bindings) >= maxSegments {
			return errors.New("too many network labels")
		}
		for _, saved := range b.Bindings {
			if saved.Segment.Label == c.Label {
				return errors.New("another local bridge already has this network label")
			}
		}
		b.Bindings = append(b.Bindings, segmentBinding{uuid.NewString(), c.Name, next, row.fingerprint})
		detail = "confirmed"
	}
	b.Revision = uuid.NewString()
	if err = writeJSON(s.Config.StateDir, segmentsFile, b); err != nil || syncDir(s.Config.StateDir) != nil {
		return errors.New("could not confirm that the network mapping was saved. Refresh the bridges")
	}
	s.audit(audit.NetworkMapping, audit.Administrator, "", detail)
	return nil
}

func (s *Service) bridgeDesktop(w http.ResponseWriter, req desktopRequest) {
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if req.Action == "bridge-set" {
		err := s.changeBridge(req.Bridge)
		write(w, err == nil, err)
		return
	}
	rows, err := s.bridgeChoices()
	write(w, rows, err)
}
