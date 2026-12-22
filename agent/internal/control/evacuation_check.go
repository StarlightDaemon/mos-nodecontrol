package control

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/jsoncheck"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

var (
	errBatchChanged = errors.New("the workload, ownership or placement changed during evacuation. Check both servers and preview evacuation again")
	errBatchVersion = errors.New("the destination could not verify its evacuation mapping. Check the destination pool and network and update both agents before evacuating")
)

// This field is added only to the signed placement response. Older senders
// can still read the capacity. No new field or secret goes into a request.
type evacuationCapacity struct {
	migration.PlacementCapacity
	Revision string `json:"evacuation_revision,omitempty"`
}

// Inspect the complete signed reply before adopting any of its fields.
// An old peer may omit the revision. A new batch still needs one.
func decodeEvacuationCapacity(raw []byte, dst *evacuationCapacity) error {
	var reply *evacuationCapacity
	if dst == nil || !jsoncheck.UniqueKeys(raw) || decode(bytes.NewReader(raw), &reply) != nil || reply == nil {
		return errBatchVersion
	}
	*dst = *reply
	return nil
}

// One execution, one workload. Never persist this as a grant or interpret a
// dashboard preview as permission to run later. Recovery uses its original
// transaction and does not construct a new evacuation check.
type evacuationCheck struct {
	grant               migration.Grant
	profile             string
	source, destination string
	backups             inventory.BackupList
}

// Bind each side to its own mapping. The revision can change across a
// remount even when all of the public names still agree.
func (s *Service) evacuationMapping(p Profile) string {
	current, err := s.profile(p.ID, "")
	if err != nil || !reflect.DeepEqual(current, p) {
		return ""
	}
	mapping := s.mappingRevision(p.Kind, p.Guest.Network)
	if mapping == "" {
		return ""
	}
	return approvalProof("evacuation-mapping", s.NodeID(), p, mapping)
}

func (s *Service) evacuationDestination(ctx context.Context, p Profile, o offer, phase string, epoch uint64) string {
	mapping := s.evacuationMapping(p)
	if mapping == "" || !validProof(callerReview(ctx)) || ctx.Err() != nil {
		return ""
	}
	return approvalProof("evacuation-destination", mapping, o.Grant, o.Guest, o.Segment, o.Layout, phase, epoch, callerReview(ctx))
}

func (s *Service) evacuationSource(ctx context.Context, p Profile, o offer) (string, error) {
	access, e := s.requireAccess(o.Grant.Destination, "workload")
	if e != nil || !validProof(access.Review) {
		return "", errBatchChanged
	}
	mapping := s.evacuationMapping(p)
	if mapping == "" || ctx.Err() != nil {
		return "", errBatchChanged
	}
	var spec string
	if p.Kind == "compose" {
		var running bool
		var err error
		spec, running, err = s.stackDigest(ctx, p.Name)
		if err != nil || !running || !validProof(spec) || o.Layout == "" || ctx.Err() != nil {
			return "", errBatchChanged
		}
	}
	return approvalProof("evacuation-source", mapping, o.Grant, spec, o.Layout, access.Review), nil
}

func (s *Service) checkEvacuationSource(ctx context.Context, a runtimeAdapter, o offer, expected string) error {
	if a.p.Kind == "compose" {
		var layout string
		if err := a.run("layout", o.Grant, &layout); err != nil || layout != o.Layout {
			return errBatchChanged
		}
	}
	source, err := s.evacuationSource(ctx, a.p, o)
	if err != nil || source == "" || source != expected {
		return errBatchChanged
	}
	return nil
}

// The free space and memory can change as the batch progresses. Evaluate
// the new readings for this workload. The identities and limits must match.
func (v evacuationCapacity) placement() (string, error) {
	if !validProof(v.Revision) || strings.Trim(v.Revision, "0") == "" {
		return "", errBatchVersion
	}
	return approvalProof(v.Revision, v.Name, v.MAC), nil
}

func (s *Service) confirmEvacuation(ctx context.Context, p Profile, o offer, check *evacuationCheck) error {
	if check == nil || check.grant != o.Grant || check.profile != approvalProof(p) || !validProof(check.source) || !validProof(check.destination) {
		return errBatchChanged
	}
	source, err := s.evacuationSource(ctx, p, o)
	if err != nil || source != check.source {
		return errBatchChanged
	}
	var current evacuationCapacity
	if err := s.rpc(ctx, o.Grant.Destination, "plan-placement", o, &current); err != nil {
		return err
	}
	dst, err := current.placement()
	if err != nil {
		return err
	}
	if dst != check.destination {
		return errBatchChanged
	}
	var one migration.Reservations
	return one.Reserve(o.Guest, current.PlacementCapacity)
}
