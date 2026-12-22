package migration

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmchannel"
)

// LiveApproval is local to one endpoint. The worker must verify its own
// protected approval, active task, administrator, placement and runtime
// in Current. A controller distinct from both peers needs its own pinned
// workload grant on each endpoint. No peer can submit this structure.
type LiveApproval struct {
	StateDir   string                                                                    `json:"-"`
	Request    string                                                                    `json:"-"`
	Initiator  string                                                                    `json:"-"`
	Plan       LivePlan                                                                  `json:"-"`
	Peer       federation.LinkAccess                                                     `json:"-"`
	Controller federation.LinkAccess                                                     `json:"-"`
	Current    func(ctx context.Context, request, initiator string, plan LivePlan) error `json:"-"`
}

func (LiveApproval) String() string     { return "[local live VM approval]" }
func (a LiveApproval) GoString() string { return a.String() }

// LiveReplyReference lets two trusted workers meet on the signed relay
// without sending the request, workload or approval to it. The reference
// can select a waiting stream. It never supplies local permission.
func LiveReplyReference[T LiveReply](p LiveProposal, plan LivePlan) (string, bool, error) {
	digest, err := p.Digest()
	intent := plan
	intent.Review = [32]byte{}
	if err != nil || !plan.valid() || intent != p.Intent {
		return "", false, ErrAuthority
	}
	kind := kindOf[T]()
	raw, _ := json.Marshal(struct {
		Protocol         string
		Kind             replyKind
		Proposal, Review [32]byte
	}{"nodecontrol/live-reply-reference/1", kind, digest, plan.Review})
	id := sha256.Sum256(raw)
	return hex.EncodeToString(id[:]), kind.sourceSends(), nil
}

func (a LiveApproval) current(ctx context.Context) error {
	if a.Current == nil || ctx.Err() != nil || a.Current(ctx, a.Request, a.Initiator, a.Plan) != nil {
		return ErrAuthority
	}
	if a.Initiator == a.Plan.Source || a.Initiator == a.Plan.Destination {
		if a.Controller != (federation.LinkAccess{}) {
			return ErrAuthority
		}
	} else {
		actor, err := federation.AccessFor(a.StateDir, a.Initiator)
		if err != nil || actor != a.Controller || !actor.Allow.Workloads || actor.Review == "" {
			return ErrAuthority
		}
	}
	return ctx.Err()
}

func (a LiveApproval) binding(ctx context.Context, v VMGuard, source bool) (vmchannel.Binding, error) {
	deadline, ok := ctx.Deadline()
	p := a.Plan
	local, peer := p.Source, p.Destination
	if !source {
		local, peer = peer, local
	}
	if !ok || !deadline.After(time.Now()) || !p.valid() || !validID(a.Request) || !validID(a.Initiator) ||
		v.ledger.Node != local || v.id != p.Workload || !validVMBinding(v.binding) || a.Peer.NodeID != peer || a.Current == nil {
		return vmchannel.Binding{}, ErrAuthority
	}
	return vmchannel.Binding{StateDir: a.StateDir, Source: p.Source, Destination: p.Destination, Access: a.Peer, Current: a.current}, nil
}

// Both ends supply the intended message and direction independently.
// Recovering a durable reply on a new TLS session requires fresh proof
// of both roles, the locally approved operation and the expected phase.
func (a LiveApproval) exchange(ctx context.Context, wire net.Conn, v VMGuard, k replyKind, sending bool, run func(*tls.Conn, func() error) error) error {
	if wire == nil {
		return ErrAuthority
	}
	source := sending == k.sourceSends()
	b, err := a.binding(ctx, v, source)
	if err != nil {
		_ = wire.Close()
		return ErrAuthority
	}
	approval, err := json.Marshal(struct {
		Kind               replyKind
		Request, Initiator string
		Plan               LivePlan
	}{k, a.Request, a.Initiator, a.Plan})
	if err != nil {
		_ = wire.Close()
		return ErrAuthority
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if b.LiveReply(ctx, wire, source, approval, func(c *tls.Conn) error {
		return run(c, func() error { return b.Check(ctx, a.Peer.NodeID) })
	}) != nil {
		return ErrAuthority
	}
	return nil
}

// SendLiveReply takes the one expected message from the durable local
// ledger. Never hold a ledger lock across network I/O. A transport ack
// means only that the other endpoint validated this particular reply.
func SendLiveReply[T LiveReply](ctx context.Context, wire net.Conn, v VMGuard, a LiveApproval) error {
	k := kindOf[T]()
	return a.exchange(ctx, wire, v, k, true, func(c *tls.Conn, current func() error) error {
		r, err := v.outbox(a.Plan, k)
		if err != nil {
			return ErrAuthority
		}
		raw, err := k.encode(r)
		if err != nil || current() != nil {
			return ErrAuthority
		}
		// Permission checks can take time. A cancellation or dispatch
		// during that interval must not publish the earlier reply.
		if now, err := v.outbox(a.Plan, k); err != nil || now != r {
			return ErrAuthority
		}
		n, err := c.Write(raw)
		if err != nil || n != len(raw) || c.CloseWrite() != nil {
			return ErrAuthority
		}
		var ack [1]byte
		if _, err := io.ReadFull(c, ack[:]); err != nil || ack[0] != byte(k) || current() != nil {
			return ErrAuthority
		}
		return nil
	})
}

// ReceiveLiveReply returns only the expected opaque reply. It cannot
// reconstruct a LiveStream or trigger a native or ownership operation.
// A lost acknowledgement is resolved against both ledgers by the caller.
func ReceiveLiveReply[T LiveReply](ctx context.Context, wire net.Conn, v VMGuard, a LiveApproval) (T, error) {
	k := kindOf[T]()
	var reply T
	var r liveReceipt
	err := a.exchange(ctx, wire, v, k, false, func(c *tls.Conn, current func() error) error {
		raw, err := io.ReadAll(io.LimitReader(c, replyLimit+1))
		if err != nil || current() != nil {
			return ErrAuthority
		}
		r, err = k.decode(a.Plan, raw)
		if err != nil || current() != nil || !v.expects(k, r) {
			return ErrAuthority
		}
		if n, err := c.Write([]byte{byte(k)}); err != nil || n != 1 || current() != nil || !v.expects(k, r) {
			return ErrAuthority
		}
		return nil
	})
	if err != nil {
		return reply, ErrAuthority
	}
	switch dst := any(&reply).(type) {
	case *LiveOffer:
		*dst = LiveOffer{r}
	case *LiveSlot:
		*dst = LiveSlot{r}
	case *LivePause:
		*dst = LivePause{r}
	case *LiveGrant:
		*dst = LiveGrant{r}
	case *LiveRunning:
		*dst = LiveRunning{r}
	case *LiveCancellation:
		*dst = LiveCancellation{r}
	default:
		return reply, ErrAuthority
	}
	return reply, nil
}
