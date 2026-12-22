package vmguard

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"sync/atomic"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmchannel"
)

// StoppedProposal is an independently authorized request to measure and
// compare a stopped disk. It grants no right to transfer the disk or change
// ownership. Each main process must supply its own request and local catalog.
// Neither a dashboard nor a relay supplies a definition, path or disk hash.
type StoppedProposal struct {
	Request, Initiator string          `json:"-"`
	Intent             migration.Grant `json:"-"`
}

func (StoppedProposal) String() string     { return "[local stopped VM proposal]" }
func (p StoppedProposal) GoString() string { return p.String() }

// StoppedAgreement captures the original link revisions and consumes a
// single connected stream. A new attempt needs a fresh local check.
type StoppedAgreement struct {
	catalog  *StoppedCatalog
	local    stoppedSelection
	proposal StoppedProposal
	native   NativeExclusion
	binding  vmchannel.Binding
	used     *atomic.Bool
}

func (StoppedAgreement) String() string     { return "[private stopped VM agreement]" }
func (a StoppedAgreement) GoString() string { return a.String() }

// PlanStopped requires an existing fence on the source and a reserved empty
// disk path on the receiving host. Authorize must check the exact local task,
// principal, control session and approval on every call, without entering
// the ledger. No ownership or disk mutations occur during planning.
func (c *StoppedCatalog) PlanStopped(ctx context.Context, stateDir string, p StoppedProposal, native NativeExclusion,
	authorize func(context.Context, StoppedProposal) error) (StoppedAgreement, error) {
	a, err := c.agreement(ctx, stateDir, p, native, authorize)
	if err != nil || a.ready(ctx) != nil {
		return StoppedAgreement{}, ErrTransfer
	}
	return a, nil
}

func (c *StoppedCatalog) agreement(ctx context.Context, stateDir string, p StoppedProposal, native NativeExclusion,
	authorize func(context.Context, StoppedProposal) error) (StoppedAgreement, error) {
	var none StoppedAgreement
	if c == nil || !c.layout.valid() || !canonical(p.Request) || !canonical(p.Initiator) ||
		native == nil || authorize == nil || ctx.Err() != nil {
		return none, ErrTransfer
	}
	local, err := c.enrolled(p.Intent)
	if err != nil || authorize(ctx, p) != nil {
		return none, ErrTransfer
	}
	e := local.endpoint
	peer := p.Intent.Source
	if e.sending {
		peer = p.Intent.Destination
	}
	links, err := e.participants(stateDir, peer, p.Initiator)
	if err != nil {
		return none, ErrTransfer
	}
	binding := vmchannel.Binding{StateDir: stateDir, Source: p.Intent.Source, Destination: p.Intent.Destination, Access: links.peer,
		Current: func(ctx context.Context) error {
			if ctx.Err() != nil || authorize(ctx, p) != nil {
				return ErrTransfer
			}
			now, err := e.participants(stateDir, peer, p.Initiator)
			if err != nil || now != links {
				return ErrTransfer
			}
			return ctx.Err()
		},
	}
	return StoppedAgreement{c, local, p, native, binding, new(atomic.Bool)}, nil
}

// The initial permissions remain necessary even between TLS messages.
// Never hold the authority or slot lock across a network operation.
func (a StoppedAgreement) ready(ctx context.Context) error {
	if a.binding.Check(ctx, a.binding.Access.NodeID) != nil {
		return ErrTransfer
	}
	c := a.catalog
	v, err := c.system.openVault(c.layout, c.base)
	if err != nil {
		return ErrTransfer
	}
	defer v.dir.Close()
	return a.local.beforeTransfer(v, func() error {
		if a.local.endpoint.sending {
			s := a.local.source
			current, err := s.d.inspect(s.a, s.sys)
			if err != nil || s.approved.Check(current) != nil {
				return ErrTransfer
			}
		}
		return ctx.Err()
	})
}

func (a StoppedAgreement) consume(ctx context.Context, wire net.Conn) ([]byte, error) {
	deadline, bounded := ctx.Deadline()
	if a.used == nil || a.used.Swap(true) || wire == nil || !bounded || !deadline.After(time.Now()) || ctx.Err() != nil {
		if wire != nil {
			_ = wire.Close()
		}
		return nil, ErrTransfer
	}
	p := a.proposal
	loc := a.catalog.locations[p.Intent.Workload]
	common, err := json.Marshal(struct {
		Request, Initiator string
		Intent             migration.Grant
		Layout             [32]byte
		Bytes              uint64
	}{p.Request, p.Initiator, p.Intent, loc.Definition.portable, loc.Approval.Bytes})
	if err != nil {
		_ = wire.Close()
		return nil, ErrTransfer
	}
	return common, nil
}

// Agree authenticates a common intent and portable layout, then exchanges
// only fixed-length measurements and receipts. A positive result is a local
// reference for the ordinary review protocol. It is never a move approval.
// Partial publication is inert. Reconcile only the identical order.
func (a StoppedAgreement) Agree(ctx context.Context, wire net.Conn) (string, error) {
	common, err := a.consume(ctx, wire)
	if err != nil {
		return "", ErrTransfer
	}
	p := a.proposal
	order := StoppedOrder{Request: p.Request, Initiator: p.Initiator}
	send := a.local.endpoint.sending
	err = a.binding.Propose(ctx, wire, send, common, func(conn *tls.Conn) error {
		if send {
			return a.proposeSource(ctx, conn, &order)
		}
		return a.proposeDestination(ctx, conn, &order)
	})
	if err != nil || a.ready(ctx) != nil || a.catalog.Current(ctx, order) != nil {
		return "", ErrTransfer
	}
	return order.Reference(), nil
}
