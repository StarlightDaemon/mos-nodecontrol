package vmguard

import (
	"context"
	"net"
	"os"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// The descriptor remains open for the whole visit. The ledger takes its
// own lock only for a short local read. Neither the worker nor the peer
// supplies a directory, VM binding, approval callback or receipt bytes.
type liveLedger func(context.Context, func(migration.VMGuard) error) error

func (a LiveAgreement) liveLedger(q LiveRequest, revision [32]byte, order migration.LiveOrder, plan migration.LivePlan) liveLedger {
	source := a.sender != nil
	node := plan.Destination
	if source {
		node = plan.Source
	}
	return func(ctx context.Context, visit func(migration.VMGuard) error) error {
		expected, err := order.Plan()
		if visit == nil || ctx.Err() != nil || err != nil || expected != plan {
			return ErrTransfer
		}
		_, err = a.withLiveDecision(ctx, q, revision, func(c catalog, dir *os.File, actual migration.LiveOrder) error {
			if actual != order || c.Node != node || !plan.MatchesStorage(source, c.Encrypted) || ctx.Err() != nil {
				return ErrTransfer
			}
			l := migration.Ledger{Node: node, Dir: (vault{dir: dir}).path()}
			for _, g := range c.Guests {
				if g.Workload != plan.Workload {
					continue
				}
				binding, ok := digest32(g.Binding)
				if !ok || g.Bytes != plan.Bytes {
					return ErrTransfer
				}
				v, err := l.BindVM(g.Workload, binding)
				if err != nil {
					return ErrTransfer
				}
				return visit(v)
			}
			return ErrTransfer
		})
		if err != nil {
			return ErrTransfer
		}
		current, err := a.loadLive(ctx, q, revision)
		if err != nil || current != order || ctx.Err() != nil {
			return ErrTransfer
		}
		return nil
	}
}

// consumeReply takes ownership of a single connected stream. Before TLS
// starts it must close a rejected stream itself. The transport consumes
// the stream on every path once the operation is handed over.
func (o LiveOperation) consumeReply(ctx context.Context, wire net.Conn, exchange func(migration.VMGuard, migration.LiveApproval) error) error {
	if wire == nil {
		return ErrTransfer
	}
	handed := false
	defer func() {
		if !handed {
			_ = wire.Close()
		}
	}()
	if _, ok := ctx.Deadline(); !ok || o.ledger == nil || exchange == nil || ctx.Err() != nil {
		return ErrTransfer
	}
	return o.ledger(ctx, func(v migration.VMGuard) error {
		a, err := o.checkedChannel(ctx)
		if err != nil {
			return ErrTransfer
		}
		handed = true
		return exchange(v, a)
	})
}

// SendLiveReply reads only the expected durable response from the
// operation's own approved ledger. It cannot reserve or dispatch a VM.
func SendLiveReply[T migration.LiveReply](ctx context.Context, wire net.Conn, o LiveOperation) error {
	return o.consumeReply(ctx, wire, func(v migration.VMGuard, a migration.LiveApproval) error {
		return migration.SendLiveReply[T](ctx, wire, v, a)
	})
}

// ReceiveLiveReply returns no message when a final decision check fails,
// even if the peer already received a transport acknowledgement.
func ReceiveLiveReply[T migration.LiveReply](ctx context.Context, wire net.Conn, o LiveOperation) (T, error) {
	var received T
	err := o.consumeReply(ctx, wire, func(v migration.VMGuard, a migration.LiveApproval) error {
		var err error
		received, err = migration.ReceiveLiveReply[T](ctx, wire, v, a)
		return err
	})
	if err != nil {
		var zero T
		return zero, ErrTransfer
	}
	return received, nil
}

// LiveConnector is local to an active worker. A relay receives one
// opaque reference and a bounded lifetime. It has no guest or disk access.
type LiveConnector func(context.Context, string) (net.Conn, error)

// ExchangeLiveReply computes the role on this host from the authenticated
// agreement and expected reply type. A sender returns a zero message.
// Only a receiver can obtain a message to apply to a local transition.
func ExchangeLiveReply[T migration.LiveReply](ctx context.Context, o LiveOperation, connect LiveConnector) (T, error) {
	var zero T
	if _, ok := ctx.Deadline(); !ok || o.ledger == nil || connect == nil || ctx.Err() != nil {
		return zero, ErrTransfer
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	a, err := o.checkedChannel(ctx)
	if err != nil {
		return zero, ErrTransfer
	}
	ref, sourceSends, err := migration.LiveReplyReference[T](o.order.Proposal, a.Plan)
	if err != nil {
		return zero, ErrTransfer
	}
	wire, err := connect(ctx, ref)
	if err != nil || wire == nil || ctx.Err() != nil {
		if wire != nil {
			_ = wire.Close()
		}
		return zero, ErrTransfer
	}
	if sourceSends == (o.sender != nil) {
		return zero, SendLiveReply[T](ctx, wire, o)
	}
	return ReceiveLiveReply[T](ctx, wire, o)
}
