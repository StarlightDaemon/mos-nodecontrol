package control

import (
	"errors"
	"maps"
	"net/http"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// A peer that ignores new JSON fields must never act on a less restrictive
// request. Bind both requirements to the signed path without a legacy retry.
func networkPath(path string, in any) string {
	var seg *networkSegment
	var protected bool
	switch req := in.(type) {
	case planAsk:
		seg, protected = req.Segment, req.ProtectedLXC || req.ProtectedCompose
	case composePlacement:
		protected = req.ProtectedCompose
	case lxcPlacement:
		seg, protected = req.Segment, req.ProtectedLXC
	case offer:
		seg, protected = req.Segment, req.Grant.Protected()
	case migration.Grant:
		protected = req.Protected()
	case *composePlacement:
		if req != nil {
			return networkPath(path, *req)
		}
	case *planAsk:
		if req != nil {
			return networkPath(path, *req)
		}
	case *lxcPlacement:
		if req != nil {
			return networkPath(path, *req)
		}
	case *offer:
		if req != nil {
			return networkPath(path, *req)
		}
	case *migration.Grant:
		if req != nil {
			return networkPath(path, *req)
		}
	}
	if protected {
		path = "protected-" + path
	}
	if seg != nil {
		return "network-" + path
	}
	return path
}

func networkRequest(r *http.Request, seg *networkSegment, protected bool) bool {
	path, mapped := strings.CutPrefix(strings.TrimPrefix(r.URL.Path, "/v1/control/"), "network-")
	return mapped == (seg != nil) && strings.HasPrefix(path, "protected-") == protected
}

// Only these reviewed facts cross a link. Never send local wiring, other
// labels, interface addresses or the list of bridges to a paired server.
type networkRoute struct {
	Source      string         `json:"source"`
	Destination string         `json:"destination"`
	Segment     networkSegment `json:"segment"`
}

func sameSegment(a, b *networkSegment) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func (s *Service) verifyBinding(entry segmentBinding) error {
	info, err := s.inspectBridge(entry.Name)
	if err != nil || !entry.matches(info) {
		return errSegmentChanged
	}
	return nil
}

func (s *Service) sourceSegment(name, mode string) (*networkSegment, error) {
	b, err := s.segments()
	if err != nil {
		return nil, err
	}
	entry, ok := b.find(name)
	if !ok {
		return nil, nil
	}
	if mode != "veth" {
		return nil, errSegmentType
	}
	if err = s.verifyBinding(entry); err != nil {
		return nil, err
	}
	return &entry.Segment, nil
}

// An approval at either end disables matching by name. A peer can name
// the agreed segment but cannot select, change or create a local device.
func (s *Service) destinationNetwork(name string, segment *networkSegment) (string, error) {
	b, err := s.segments()
	if err != nil {
		return "", err
	}
	if segment == nil {
		if _, ok := b.find(name); ok {
			return "", errors.New("the source must also approve a label for this network before moving")
		}
		return name, nil
	}
	if !segment.valid() || !bridgeName.MatchString(name) {
		return "", errSegmentMissing
	}
	for _, entry := range b.Bindings {
		if entry.Segment.Label != segment.Label {
			continue
		}
		if entry.Segment != *segment {
			return "", errSegmentConflict
		}
		if err = s.verifyBinding(entry); err != nil {
			return "", err
		}
		return entry.Name, nil
	}
	return "", errSegmentMissing
}

func (s *Service) resolvePlacement(p *lxcPlacement, ps []Profile) error {
	if p.Segment != nil && p.Fields["lxc.net.0.type"] != "veth" {
		return errSegmentType
	}
	name, err := s.destinationNetwork(p.Fields["lxc.net.0.link"], p.Segment)
	if err != nil {
		return err
	}
	for _, saved := range ps {
		if saved.ID == p.ID && !canPrepareNetwork(saved, name, p.Segment) {
			return errProfileNetwork
		}
	}
	if p.Segment != nil {
		p.Fields = maps.Clone(p.Fields)
		p.Fields["lxc.net.0.link"] = name
	}
	if p.MappingRevision != "" && p.MappingRevision != s.mappingRevision("lxc", name) {
		return errMappingChanged
	}
	return nil
}

// An older same-name profile can acquire a local administrator's label
// when prepared again. A pinned label is never silently removed or changed.
func canPrepareNetwork(p Profile, name string, seg *networkSegment) bool {
	return p.Guest.Network == name && (p.Segment == nil || sameSegment(p.Segment, seg))
}

func (s *Service) checkSourceNetwork(p Profile) error {
	if p.Kind != "lxc" {
		return nil
	}
	seg, err := s.sourceSegment(p.Guest.Network, "veth")
	if err != nil {
		return err
	}
	if !sameSegment(seg, p.Segment) {
		return errProfileNetwork
	}
	return nil
}

func (s *Service) resolveOffer(p Profile, o offer) (migration.Guest, error) {
	guest := o.Guest
	if p.Kind != "lxc" {
		if o.Segment != nil || o.MappingRevision != "" {
			return guest, errSegmentType
		}
		return guest, nil
	}
	if !sameSegment(o.Segment, p.Segment) {
		return guest, errProfileNetwork
	}
	local, err := s.destinationNetwork(guest.Network, o.Segment)
	if err != nil {
		return guest, err
	}
	if local != p.Guest.Network {
		return guest, errProfileNetwork
	}
	if o.MappingRevision != "" && o.MappingRevision != s.mappingRevision("lxc", local) {
		return guest, errMappingChanged
	}
	guest.Network = local
	return guest, nil
}

func networkAnswer(ask planAsk, f planFacts) error {
	if f.NeedsSegment {
		if ask.Kind != "lxc" || ask.Segment == nil || !ask.Segment.valid() || f.Network != nil || f.MappingRevision != "" {
			return errProfileNetwork
		}
		return errSegmentMissing
	}
	if ask.ProtectedLXC != f.ProtectedLXC || ask.ProtectedCompose != f.ProtectedCompose {
		return errDestinationProtection
	}
	if ask.Segment == nil {
		if f.Network != nil {
			return errProfileNetwork
		}
		return nil
	}
	if f.Network == nil || f.Network.Source != ask.Guest.Network ||
		f.Network.Segment != *ask.Segment || !bridgeName.MatchString(f.Network.Destination) || f.MappingRevision == "" {
		return errors.New("the destination did not confirm the reviewed network label. Check both servers and their plugin versions")
	}
	return nil
}
