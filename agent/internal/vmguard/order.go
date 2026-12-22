package vmguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// StoppedOrder is supplied independently by the trusted task on each
// endpoint. Request is the common request ID issued at the initiating
// dashboard. It is not a bearer credential or a local task database ID.
type StoppedOrder struct {
	Request, Initiator string    `json:"-"`
	Offer              DiskOffer `json:"-"`
	From, To           [32]byte  `json:"-"`
}

func (StoppedOrder) String() string     { return "[private stopped VM order]" }
func (o StoppedOrder) GoString() string { return o.String() }

// Reference identifies an already agreed order on the signed control
// connection. Never forward a disk manifest or permission record there.
func (o StoppedOrder) Reference() string {
	sum := o.digest()
	return hex.EncodeToString(sum[:])
}

func (o StoppedOrder) digest() [32]byte {
	raw, _ := json.Marshal(struct {
		Protocol, Request, Initiator string
		Offer                        DiskOffer
		From, To                     [32]byte
	}{"nodecontrol/stopped-vm-order/1", o.Request, o.Initiator, o.Offer, o.From, o.To})
	return sha256.Sum256(raw)
}

// StoppedRequest is local only. Authorize checks the exact, still active
// task and administrator authority as well as runtime compatibility. It
// must not take a ledger lock or start a guest. It runs again inside the
// native and ledger locks before ownership can change.
type StoppedRequest struct {
	// Session is the current local unlock revision. It limits a pending
	// review only. A durable job can recover under the same verified account.
	Session             uint64                                    `json:"-"`
	StateDir, Principal string                                    `json:"-"`
	Order               StoppedOrder                              `json:"-"`
	Authorize           func(context.Context, StoppedOrder) error `json:"-"`
}

func (StoppedRequest) String() string     { return "[local stopped VM request]" }
func (r StoppedRequest) GoString() string { return r.String() }

type stoppedEndpoint struct {
	ledger    migration.Ledger
	intent    migration.Grant
	sys       localSystem
	sending   bool
	prior     migration.Grant
	placement func(DiskOffer) ([32]byte, error)
}

func (s StoppedSource) endpoint() stoppedEndpoint {
	return stoppedEndpoint{ledger: s.ledger, intent: s.intent, sys: s.sys, sending: true, placement: s.Placement}
}

func (t StoppedTarget) endpoint() stoppedEndpoint {
	// The retained registration is caller-owned. Do not follow a mutable
	// pointer from a previous review into a later approval.
	var grant migration.Grant
	if t.Prior != nil {
		prior := *t.Prior
		grant = prior.Grant
		t.Prior = &prior
	}
	return stoppedEndpoint{ledger: t.Ledger, intent: t.Intent, sys: t.Slot.sys, prior: grant, placement: t.Placement}
}

// Placement binds the actual source object and complete local definition.
// The peer only needs the resulting digest for the common review.
func (s StoppedSource) Placement(o DiskOffer) ([32]byte, error) {
	want, err := s.d.offer(s.a, s.intent, o.Manifest)
	if err != nil || want != o || s.a.Encrypted != s.intent.ProtectedVM || s.ledger.Node != s.intent.Source {
		return [32]byte{}, ErrTransfer
	}
	current, err := s.d.inspect(s.a, s.sys)
	if err != nil || s.approved.Check(current) != nil {
		return [32]byte{}, ErrTransfer
	}
	return current.binding, nil
}

// Placement covers the protected destination directory and the exact
// retained registration on a return. Staging may create the new file
// later. The verified parent and the previous disk must not change.
func (t StoppedTarget) Placement(o DiskOffer) ([32]byte, error) {
	slot := t.Slot
	if !slot.validOffer(t.Ledger.Node, t.Intent.Source, t.Intent, o) {
		return [32]byte{}, ErrTransfer
	}
	// Staging and installation already own the directory lock when
	// rechecking authorization. Observe the live binding without trying
	// to acquire that same lock. Mutations still require holdDirectory.
	parent, err := slot.sys.observe(slot.d, slot.a, true, nil)
	if err != nil || slot.parent.Check(parent) != nil {
		return [32]byte{}, ErrTransfer
	}
	var retained [32]byte
	var grant migration.Grant
	if old := t.Prior; old != nil {
		g := old.Grant
		prev := g
		prev.Digest = ""
		_, digestOK := digest32(g.Digest)
		if !prev.ValidVMIntent() || !digestOK || g.Workload != t.Intent.Workload || g.Source != t.Intent.Destination ||
			g.Destination != t.Intent.Source || g.Epoch+1 != t.Intent.Epoch || g.Transaction == t.Intent.Transaction ||
			slot.d.portable != old.Definition.portable || slot.d.disk == old.Definition.disk || slot.a.Bytes != old.Approval.Bytes ||
			slot.a.Pool != old.Approval.Pool {
			return [32]byte{}, ErrTransfer
		}
		current, err := old.Definition.inspect(old.Approval, slot.sys)
		if err != nil || old.Registration.Check(current) != nil {
			return [32]byte{}, ErrTransfer
		}
		retained, grant = current.binding, g
	}
	raw, _ := json.Marshal(struct {
		Protocol         string
		Parent, Retained [32]byte
		Prior            migration.Grant
	}{"nodecontrol/stopped-vm-target/1", slot.parent.binding, retained, grant})
	return sha256.Sum256(raw), nil
}

func (e stoppedEndpoint) validate(o StoppedOrder) (string, error) {
	if !canonical(o.Request) || !canonical(o.Initiator) || o.From == ([32]byte{}) || o.To == ([32]byte{}) || o.From == o.To {
		return "", ErrTransfer
	}
	expected, peer := o.From, e.intent.Destination
	if !e.sending {
		expected, peer = o.To, e.intent.Source
	}
	if got, err := e.placement(o.Offer); err != nil || got != expected {
		return "", ErrTransfer
	}
	return peer, nil
}

// Only at the beginning of a review or connection. Re-entering a ledger
// during a transfer would conflict with its own exclusive operation.
func (e stoppedEndpoint) position(o StoppedOrder) bool {
	phase, _, g, err := e.ledger.Inspect(e.intent.Workload)
	if err != nil {
		return false
	}
	if e.sending {
		return phase == "fenced" && g == e.intent || (phase == "relinquished" || phase == "transferred") && g == o.Offer.Grant
	}
	switch phase {
	case "":
		return e.prior == (migration.Grant{})
	case "prepared", "owner":
		return g == o.Offer.Grant
	case "transferred":
		return e.prior != (migration.Grant{}) && g == e.prior
	}
	return false
}
