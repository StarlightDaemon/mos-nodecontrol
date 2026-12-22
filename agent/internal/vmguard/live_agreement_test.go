package vmguard

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

type liveMembers struct {
	reviewedPeers
	left, right string
}

func liveGroup(t *testing.T, who string) liveMembers {
	t.Helper()
	_, left, src := testMember(t)
	_, right, dst := testMember(t)
	pairMember(t, left, dst, 2)
	pairMember(t, right, src, 1)
	var actor string
	switch who {
	case "source":
		actor = src.NodeID
	case "destination":
		actor = dst.NodeID
	case "dashboard":
		_, _, controller := testMember(t)
		actor = controller.NodeID
		pairMember(t, left, controller, 3)
		pairMember(t, right, controller, 3)
	default:
		t.Fatal("unknown initiator")
	}
	x := observeBoot(t, bootOn(t, false, src.NodeID))
	return liveMembers{liveChecksOn(t, x, dst.NodeID, actor), left, right}
}

func (m liveMembers) pair(t *testing.T, ctx context.Context) (LiveAgreement, LiveAgreement) {
	t.Helper()
	a, err := m.s.PlanLive(ctx, m.left, m.p)
	must(t, err)
	b, err := m.d.PlanLive(ctx, m.right, m.p)
	must(t, err)
	return a, b
}

func exchangeLive(t *testing.T, ctx context.Context, a, b LiveAgreement, success bool) migration.LiveOrder {
	t.Helper()
	left, right := net.Pipe()
	l, r := &captureConn{Conn: left}, &captureConn{Conn: right}
	var dst migration.LiveOrder
	done := make(chan error, 1)
	go func() {
		var err error
		dst, err = b.Agree(ctx, r)
		done <- err
	}()
	src, err := a.Agree(ctx, l)
	remote := <-done
	if !success {
		if err == nil || remote == nil || src != (migration.LiveOrder{}) || dst != (migration.LiveOrder{}) {
			t.Fatal("failed conversation released a review")
		}
		return migration.LiveOrder{}
	}
	must(t, err)
	must(t, remote)
	plan, err := src.Plan()
	must(t, err)
	if src != dst || plan.Review == ([32]byte{}) {
		t.Fatal("different review")
	}
	for _, wire := range []*captureConn{l, r} {
		for _, private := range [][]byte{[]byte(src.Proposal.Request), []byte(src.Proposal.Intent.Workload), src.From[:], src.To[:], plan.Review[:]} {
			if bytes.Contains(wire.Bytes(), private) {
				t.Fatal("relay exposed a measurement")
			}
		}
	}
	return src
}

func TestLiveAgreementAcrossMembers(t *testing.T) {
	for _, who := range []string{"source", "destination", "dashboard"} {
		t.Run(who, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			m := liveGroup(t, who)
			a, b := m.pair(t, ctx)
			unauthenticated, fake := m.order(t, ctx)
			if _, err := a.tryOffer(ctx, fake); err == nil {
				t.Fatal("offer before agreement")
			}
			o := exchangeLive(t, ctx, a, b, true)
			if o.From == unauthenticated.From || o.To == unauthenticated.To {
				t.Fatal("missing link revisions")
			}
			exchangeLive(t, ctx, a, b, false)
			for _, v := range []any{a, b} {
				raw, err := json.Marshal(v)
				must(t, err)
				if string(raw) != "{}" || strings.Contains(fmt.Sprintf("%v %#v", v, v), m.p.Request) {
					t.Fatal("agreement leaked")
				}
			}
			if _, err := a.tryOffer(ctx, fake); err == nil {
				t.Fatal("different approval")
			}
			plan, err := o.Plan()
			must(t, err)
			if _, err := b.tryOffer(ctx, plan); err == nil {
				t.Fatal("receiver offered")
			}
			offer, err := a.tryOffer(ctx, plan)
			must(t, err)
			_, err = b.tryReserve(ctx, plan.Source, offer, plan)
			must(t, err)
		})
	}
}

func withdrawLive(t *testing.T, dir, node string) {
	t.Helper()
	access, err := federation.AccessFor(dir, node)
	must(t, err)
	access.Allow.Workloads = false
	must(t, federation.SetAccess(dir, access))
}

func TestLiveAgreementBindsAllGrantRevisions(t *testing.T) {
	for _, role := range []string{"sending", "receiving", "left-dashboard", "right-dashboard"} {
		t.Run(role, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			m := liveGroup(t, "dashboard")
			a, b := m.pair(t, ctx)
			order := exchangeLive(t, ctx, a, b, true)
			approved, err := order.Plan()
			must(t, err)
			dir, node := m.left, m.p.Intent.Destination
			left := role == "sending" || role == "left-dashboard"
			if !left {
				dir, node = m.right, m.p.Intent.Source
			}
			if strings.Contains(role, "dashboard") {
				node = m.p.Initiator
			}
			withdrawLive(t, dir, node)
			if left {
				if _, err = m.s.PlanLive(ctx, m.left, m.p); err == nil {
					t.Fatal("planned a disallowed source")
				}
			} else if _, err = m.d.PlanLive(ctx, m.right, m.p); err == nil {
				t.Fatal("planned a disallowed replica")
			}
			allowMove(t, dir, node)
			reset, target := m.pair(t, ctx)
			revised := exchangeLive(t, ctx, reset, target, true)
			if (revised.From == order.From) == left || (revised.To == order.To) != left {
				t.Fatal("unchanged evidence on the reauthorized host")
			}
			if left {
				if _, err := a.tryOffer(ctx, approved); err == nil {
					t.Fatal("old sender survived revocation")
				}
				if _, err := reset.tryOffer(ctx, approved); err == nil {
					t.Fatal("new sender used old review")
				}
			} else {
				offer, err := a.tryOffer(ctx, approved)
				must(t, err)
				if _, err := b.tryReserve(ctx, approved.Source, offer, approved); err == nil {
					t.Fatal("old destination survived revocation")
				}
				if _, err := target.tryReserve(ctx, approved.Source, offer, approved); err == nil {
					t.Fatal("new destination used old review")
				}
			}
		})
	}
}

func TestLiveAgreementRejectsDifferentIntent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	m := liveGroup(t, "dashboard")
	for _, change := range []string{"initiator", "request", "transaction", "layout", "storage", "epoch"} {
		t.Run(change, func(t *testing.T) {
			other := m.p
			switch change {
			case "initiator":
				other.Initiator = m.p.Intent.Source
			case "request":
				other.Request = uuid.NewString()
			case "transaction":
				other.Intent.Transaction = uuid.NewString()
			case "layout":
				other.Intent.Layout[0]++
			case "storage":
				other.Intent.DestinationEncrypted = true
			case "epoch":
				other.Intent.Epoch++
			}
			d := m.d
			d.qualify = knownLive(other, false)
			a, err := m.s.PlanLive(ctx, m.left, m.p)
			must(t, err)
			b, err := d.PlanLive(ctx, m.right, other)
			must(t, err)
			exchangeLive(t, ctx, a, b, false)
		})
	}
}

func allowReview(ctx context.Context, _ migration.LiveOrder) error { return ctx.Err() }

// Exercise the lower-level channel with a simulated decision. Production
// authorizations are reconstructed from the local protected records.
func (a LiveAgreement) Authorize(ctx context.Context, approved migration.LivePlan,
	check func(context.Context, migration.LiveOrder) error) (LiveOperation, error) {
	if a.agreed == nil || a.agreed.Load() == nil {
		return LiveOperation{}, ErrTransfer
	}
	o := *a.agreed.Load()
	if plan, err := o.Plan(); err != nil || plan != approved {
		return LiveOperation{}, ErrTransfer
	}
	return a.authorize(ctx, o, check)
}

func (a LiveAgreement) tryOffer(ctx context.Context, approved migration.LivePlan) (migration.LiveOffer, error) {
	op, err := a.Authorize(ctx, approved, allowReview)
	if err != nil {
		return migration.LiveOffer{}, err
	}
	return op.Offer(ctx)
}

func (a LiveAgreement) tryReserve(ctx context.Context, source string, offer migration.LiveOffer, approved migration.LivePlan) (migration.LiveSlot, error) {
	op, err := a.Authorize(ctx, approved, allowReview)
	if err != nil {
		return migration.LiveSlot{}, err
	}
	return op.Reserve(ctx, source, offer)
}

func TestLiveAgreementUsesSameApprovalOnBothChannels(t *testing.T) {
	for _, who := range []string{"source", "destination", "dashboard"} {
		t.Run(who, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			m := liveGroup(t, who)
			a, b := m.pair(t, ctx)
			order := exchangeLive(t, ctx, a, b, true)
			plan, err := order.Plan()
			must(t, err)
			valid := true
			check := func(_ context.Context, got migration.LiveOrder) error {
				if !valid || got != order {
					return ErrTransfer
				}
				return nil
			}
			if _, err := a.Authorize(ctx, plan, nil); err == nil {
				t.Fatal("missing local authority")
			}
			src, err := a.Authorize(ctx, plan, check)
			must(t, err)
			dst, err := b.Authorize(ctx, plan, check)
			must(t, err)
			left, err := src.checkedChannel(ctx)
			must(t, err)
			right, err := dst.checkedChannel(ctx)
			must(t, err)
			for _, approval := range []migration.LiveApproval{left, right} {
				if (approval.Controller.NodeID == m.p.Initiator) != (who == "dashboard") ||
					approval.Current(ctx, uuid.NewString(), m.p.Initiator, plan) == nil ||
					approval.Current(ctx, m.p.Request, uuid.NewString(), plan) == nil ||
					approval.Current(ctx, m.p.Request, m.p.Initiator, m.p.Intent) == nil {
					t.Fatal("channel accepted changed authority")
				}
			}
			offer, err := src.Offer(ctx)
			must(t, err)
			target, err := m.d.disk.Registration.Guard(m.ledger, plan.Workload, m.dst.read(t))
			must(t, err)
			done := make(chan error, 1)
			l, r := net.Pipe()
			go func() { done <- migration.SendLiveReply[migration.LiveOffer](ctx, l, m.x.b.guard, left) }()
			received, err := migration.ReceiveLiveReply[migration.LiveOffer](ctx, r, target, right)
			sent := <-done
			must(t, err)
			must(t, sent)
			if received != offer {
				t.Fatal("changed offer")
			}
			slot, err := dst.Reserve(ctx, plan.Source, received)
			must(t, err)
			l, r = net.Pipe()
			go func() { done <- migration.SendLiveReply[migration.LiveSlot](ctx, r, target, right) }()
			ack, err := migration.ReceiveLiveReply[migration.LiveSlot](ctx, l, m.x.b.guard, left)
			sent = <-done
			must(t, err)
			must(t, sent)
			if ack != slot {
				t.Fatal("changed slot")
			}
			valid = false
			if _, err := src.checkedChannel(ctx); err == nil {
				t.Fatal("lost task authority")
			}
			if right.Current(ctx, m.p.Request, m.p.Initiator, plan) == nil {
				t.Fatal("old channel remained authorized")
			}
			if _, err := b.Authorize(ctx, plan, check); err == nil {
				t.Fatal("reopened without authority")
			}
			l, r = net.Pipe()
			go func() { done <- migration.SendLiveReply[migration.LiveSlot](ctx, r, target, right) }()
			ack, err = migration.ReceiveLiveReply[migration.LiveSlot](ctx, l, m.x.b.guard, left)
			if sent = <-done; sent == nil || err == nil || ack != (migration.LiveSlot{}) {
				t.Fatal("replayed revoked reply")
			}
		})
	}
}

type revokeAtReplica struct {
	release func() error
	count   int
}

func (x *revokeAtReplica) WithStopped(_ context.Context, _ Approval, f func() error) error {
	x.count++
	if x.count == 2 {
		if err := x.release(); err != nil {
			return err
		}
	}
	return f()
}

func TestLiveAgreementRefusesChangesDuringSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	m := liveGroup(t, "dashboard")
	before, err := m.x.b.guard.Outstanding()
	must(t, err)
	access, err := federation.AccessFor(m.right, m.p.Initiator)
	must(t, err)
	access.Allow.Workloads = false
	change := &revokeAtReplica{release: func() error { return federation.SetAccess(m.right, access) }}
	m.d.native = change
	a, b := m.pair(t, ctx)
	exchangeLive(t, ctx, a, b, false)
	if change.count != 2 || a.agreed.Load() != nil || b.agreed.Load() != nil {
		t.Fatal("did not withdraw between measurements")
	}
	if run, err := m.x.b.guard.Outstanding(); err != nil || run != before || run == (migration.VMRun{}) {
		t.Fatal("changed source hold")
	}
}

func TestLiveAgreementChannelSeparationAndCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	m := liveGroup(t, "source")
	for _, fault := range []string{"stopped", "closed", "cancelled", "unbounded", "stale-task", "wrong-node"} {
		t.Run(fault, func(t *testing.T) {
			a, b := m.pair(t, ctx)
			left, right := net.Pipe()
			defer right.Close()
			bounded, stop := context.WithCancel(ctx)
			defer stop()
			done := make(chan error, 1)
			switch fault {
			case "stopped":
				digest, err := m.p.Digest()
				must(t, err)
				go func() { done <- b.binding.Propose(ctx, right, false, digest[:], func(*tls.Conn) error { return nil }) }()
			case "closed":
				must(t, right.Close())
			case "cancelled":
				stop()
			case "unbounded":
				bounded = t.Context()
			case "stale-task":
				current := true
				m.s.qualify = func(context.Context, migration.LiveProposal, bool) ([32]byte, error) {
					if current {
						return [32]byte{1}, nil
					}
					return [32]byte{2}, nil
				}
				var err error
				a, err = m.s.PlanLive(ctx, m.left, m.p)
				must(t, err)
				current = false
				m.s.qualify = knownLive(m.p, true)
			case "wrong-node":
				if _, err := m.s.PlanLive(ctx, m.right, m.p); err == nil {
					t.Fatal("wrong signing directory")
				}
				must(t, right.Close())
			}
			if got, err := a.Agree(bounded, left); err == nil || got != (migration.LiveOrder{}) {
				t.Fatal("returned unverified order")
			}
			if fault == "stopped" && <-done == nil {
				t.Fatal("cross-protocol acceptance")
			}
			if a.agreed.Load() != nil {
				t.Fatal("failed exchange stored a result")
			}
			if _, err := a.Agree(ctx, nil); err == nil {
				t.Fatal("reused a failed channel")
			}
		})
	}
}
