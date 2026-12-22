package vmguard

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"sync/atomic"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmchannel"
)

// LiveAgreement consumes one connected stream. Neither the relay nor an
// initiating dashboard supplies a placement, disk name or local decision.
// Copies share a single attempt. Agreement alone grants no transfer rights.
type LiveAgreement struct {
	proposal      migration.LiveProposal
	binding       vmchannel.Binding
	links         participants
	qualification [32]byte
	sender        *LiveSender
	receiver      *LiveReceiver
	used          *atomic.Bool
	agreed        *atomic.Pointer[migration.LiveOrder]
}

func (LiveAgreement) String() string     { return "[private live VM agreement]" }
func (a LiveAgreement) GoString() string { return a.String() }

// Local checks the role and identity selected on this host. It does not
// replace the current grant and qualification checks performed at use.
func (a LiveAgreement) Local(dir, node string, p migration.LiveProposal) bool {
	if a.proposal != p || dir == "" || a.binding.StateDir != dir || (a.sender == nil) == (a.receiver == nil) {
		return false
	}
	if a.sender != nil {
		return node == p.Intent.Source && a.links.peer.NodeID == p.Intent.Destination
	}
	return node == p.Intent.Destination && a.links.peer.NodeID == p.Intent.Source
}

func (s LiveSender) PlanLive(ctx context.Context, stateDir string, p migration.LiveProposal) (LiveAgreement, error) {
	a, q, err := planLive(ctx, stateDir, p, true, s.qualify)
	if err != nil || !vmName.MatchString(s.name) || s.host.reader == nil {
		return LiveAgreement{}, ErrTransfer
	}
	s.qualify = q
	a.sender = &s
	return a, nil
}

func (r LiveReceiver) PlanLive(ctx context.Context, stateDir string, p migration.LiveProposal) (LiveAgreement, error) {
	a, q, err := planLive(ctx, stateDir, p, false, r.qualify)
	if err != nil || !r.layout.valid() || r.layout.Node != p.Intent.Destination ||
		len(r.layout.Guests) != 1 || r.layout.Guests[0].Workload != p.Intent.Workload {
		return LiveAgreement{}, ErrTransfer
	}
	r.qualify = q
	a.receiver = &r
	return a, nil
}

func planLive(ctx context.Context, dir string, p migration.LiveProposal, source bool, qualify LiveQualification) (LiveAgreement, LiveQualification, error) {
	var none LiveAgreement
	local, peer := p.Intent.Source, p.Intent.Destination
	if !source {
		local, peer = peer, local
	}
	if _, err := p.Digest(); err != nil || ctx.Err() != nil || qualify == nil {
		return none, nil, ErrTransfer
	}
	links, err := vmParticipants(dir, local, peer, p.Initiator)
	if err != nil {
		return none, nil, ErrTransfer
	}
	// Retain both local grant revisions in the placement. Removing and
	// restoring a permission cannot revive a previous review.
	pinned := func(ctx context.Context, actual migration.LiveProposal, sending bool) ([32]byte, error) {
		if actual != p || sending != source {
			return [32]byte{}, ErrTransfer
		}
		host, err := qualify.evidence(ctx, p, source)
		if err != nil {
			return [32]byte{}, ErrTransfer
		}
		now, err := vmParticipants(dir, local, peer, p.Initiator)
		if err != nil || now != links || ctx.Err() != nil {
			return [32]byte{}, ErrTransfer
		}
		raw, _ := json.Marshal(struct {
			Protocol, Local  string
			Peer, Controller federation.LinkAccess
			Host             [32]byte
		}{"nodecontrol/live-vm-participants/1", links.fingerprint, links.peer, links.controller, host})
		return sha256.Sum256(raw), nil
	}
	initial, err := pinned(ctx, p, source)
	if err != nil {
		return none, nil, ErrTransfer
	}
	// A changed qualification must invalidate the current conversation,
	// including a change before the first native observation.
	current := func(ctx context.Context, actual migration.LiveProposal, sending bool) ([32]byte, error) {
		value, err := pinned(ctx, actual, sending)
		if err != nil || value != initial {
			return [32]byte{}, ErrTransfer
		}
		return value, nil
	}
	b := vmchannel.Binding{StateDir: dir, Source: p.Intent.Source, Destination: p.Intent.Destination, Access: links.peer,
		Current: func(ctx context.Context) error {
			_, err := current(ctx, p, source)
			return err
		}}
	return LiveAgreement{proposal: p, binding: b, links: links, qualification: initial, used: new(atomic.Bool), agreed: new(atomic.Pointer[migration.LiveOrder])}, current, nil
}

// JoinLive selects only the initial review for the approved proposal.
// The relay gets a purpose-specific reference. It cannot supply a plan.
func (a LiveAgreement) JoinLive(ctx context.Context, connect LiveConnector) (migration.LiveOrder, error) {
	var none migration.LiveOrder
	intent, err := a.proposal.Digest()
	if _, ok := ctx.Deadline(); !ok || err != nil || connect == nil || a.used == nil || a.used.Swap(true) ||
		a.agreed == nil || (a.sender == nil) == (a.receiver == nil) || ctx.Err() != nil ||
		a.binding.Check(ctx, a.binding.Access.NodeID) != nil {
		return none, ErrTransfer
	}
	raw, _ := json.Marshal(struct {
		Protocol string
		Intent   [32]byte
	}{"nodecontrol/live-vm-review-reference/1", intent})
	ref := sha256.Sum256(raw)
	wire, err := connect(ctx, hex.EncodeToString(ref[:]))
	if err != nil || wire == nil || ctx.Err() != nil {
		if wire != nil {
			_ = wire.Close()
		}
		return none, ErrTransfer
	}
	return a.exchange(ctx, wire, intent)
}

// Agree returns the common review only after independent observations at
// both ends. A lost acknowledgement can leave a single inert reference.
// No native lock or process handle spans a network operation.
func (a LiveAgreement) Agree(ctx context.Context, wire net.Conn) (migration.LiveOrder, error) {
	var none migration.LiveOrder
	intent, err := a.proposal.Digest()
	if a.used == nil || a.used.Swap(true) || err != nil || wire == nil || a.agreed == nil || (a.sender == nil) == (a.receiver == nil) {
		if wire != nil {
			_ = wire.Close()
		}
		return none, ErrTransfer
	}
	return a.exchange(ctx, wire, intent)
}

func (a LiveAgreement) exchange(ctx context.Context, wire net.Conn, intent [32]byte) (migration.LiveOrder, error) {
	order := migration.LiveOrder{Proposal: a.proposal}
	err := a.binding.ProposeLive(ctx, wire, a.sender != nil, intent, func(conn *tls.Conn) error {
		if a.sender != nil {
			return a.sender.proposeLive(ctx, conn, &order)
		}
		return a.receiver.proposeLive(ctx, conn, &order)
	})
	if err != nil || a.binding.Check(ctx, a.binding.Access.NodeID) != nil {
		return migration.LiveOrder{}, ErrTransfer
	}
	a.agreed.Store(&order)
	return order, nil
}

func (s LiveSender) proposeLive(ctx context.Context, conn io.ReadWriter, order *migration.LiveOrder) error {
	from, err := s.Measure(ctx, order.Proposal)
	var review [32]byte
	order.From = from
	if err != nil || !putMeasure(conn, from) || !getMeasure(conn, &order.To) || !getMeasure(conn, &review) {
		return ErrTransfer
	}
	plan, err := order.Plan()
	if err != nil || review != plan.Review {
		return ErrTransfer
	}
	now, err := s.Measure(ctx, order.Proposal)
	var receipt [32]byte
	if err != nil || now != from || !putMeasure(conn, review) || !getMeasure(conn, &receipt) || receipt != review {
		return ErrTransfer
	}
	return nil
}

func (r LiveReceiver) proposeLive(ctx context.Context, conn io.ReadWriter, order *migration.LiveOrder) error {
	if !getMeasure(conn, &order.From) {
		return ErrTransfer
	}
	to, err := r.Measure(ctx, order.Proposal)
	if err != nil {
		return ErrTransfer
	}
	order.To = to
	plan, err := order.Plan()
	var reply [32]byte
	if err != nil || !putMeasure(conn, to) || !putMeasure(conn, plan.Review) || !getMeasure(conn, &reply) || reply != plan.Review {
		return ErrTransfer
	}
	now, err := r.Measure(ctx, order.Proposal)
	if err != nil || now != to || !putMeasure(conn, plan.Review) {
		return ErrTransfer
	}
	return nil
}
