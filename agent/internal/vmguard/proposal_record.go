package vmguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"golang.org/x/sys/unix"
)

const proposalProtocol = "nodecontrol/stopped-vm-local-proposal/1"

type recordedProposal struct {
	Request   string
	Initiator string
	Intent    migration.Grant
	Binding   string
	Withdrawn bool
	Previous  string `json:",omitempty"`
	Reference string `json:",omitempty"`
}

func (recordedProposal) String() string     { return "[private VM proposal record]" }
func (p recordedProposal) GoString() string { return p.String() }

func proposalName(request string) string { return ".vm-" + request + ".proposal" }

func (r recordedProposal) proposal() StoppedProposal {
	return StoppedProposal{r.Request, r.Initiator, r.Intent}
}

// The record carries no MOS session, account identifier, domain XML, disk
// path or usable peer grant. Reconstruct the binding independently from the
// verified local account, registered objects and original workload grants.
func (c *StoppedCatalog) bindProposal(state, principal string, p StoppedProposal) (recordedProposal, error) {
	var none recordedProposal
	if _, ok := digest32(principal); !ok || !canonical(p.Request) || !canonical(p.Initiator) {
		return none, ErrTransfer
	}
	x, err := c.enrolled(p.Intent)
	if err != nil {
		return none, ErrTransfer
	}
	peer := p.Intent.Source
	if x.endpoint.sending {
		peer = p.Intent.Destination
	}
	links, err := x.endpoint.participants(state, peer, p.Initiator)
	if err != nil {
		return none, ErrTransfer
	}
	loc := c.locations[p.Intent.Workload]
	current, err := c.system.observe(loc.Definition, loc.Approval, loc.Receiving, nil)
	if err != nil || c.bindings[loc.Workload].Check(current) != nil {
		return none, ErrTransfer
	}
	var retained Registration
	if prior := loc.Prior; prior != nil {
		retained, err = prior.Definition.inspect(prior.Approval, c.system)
		if err != nil || prior.Registration.Check(retained) != nil {
			return none, ErrTransfer
		}
	}
	raw, err := json.Marshal(struct {
		Protocol, Request, Initiator, Principal, Identity string
		Intent, Prior                                     migration.Grant
		Peer, Controller                                  federation.LinkAccess
		Location, Retained, Layout                        [32]byte
		Receiving                                         bool
	}{proposalProtocol, p.Request, p.Initiator, principal, links.fingerprint, p.Intent, x.endpoint.prior,
		links.peer, links.controller, current.binding, retained.binding, loc.Definition.portable, loc.Receiving})
	if err != nil {
		return none, ErrTransfer
	}
	hash := sha256.Sum256(raw)
	return recordedProposal{Request: p.Request, Initiator: p.Initiator, Intent: p.Intent, Binding: hex.EncodeToString(hash[:])}, nil
}

func (c *StoppedCatalog) readProposal(dir *os.File, request string) (recordedProposal, error) {
	var got recordedProposal
	if !canonical(request) || c.records().readRecord(dir, proposalName(request), proposalProtocol, &got) != nil || got.Request != request {
		return recordedProposal{}, ErrTransfer
	}
	return got, nil
}

// ApprovedProposal runs during disk transfer as well as during planning.
// It never takes the ledger or staging lock. The final read observes a
// withdrawal or replacement while the local binding was being recomputed.
func (c *StoppedCatalog) ApprovedProposal(ctx context.Context, state, request, principal string) (StoppedProposal, error) {
	var empty StoppedProposal
	if c == nil || ctx.Err() != nil || !canonical(request) || !c.layout.valid() {
		return empty, ErrTransfer
	}
	v, err := c.system.openVault(c.layout, c.base)
	if err != nil {
		return empty, ErrTransfer
	}
	defer v.dir.Close()
	r, err := c.readProposal(v.dir, request)
	if err != nil || r.Withdrawn {
		return empty, ErrTransfer
	}
	want, err := c.bindProposal(state, principal, r.proposal())
	if err != nil {
		return empty, ErrTransfer
	}
	if r.Previous != "" {
		o, err := c.readOrder(v.dir, r.Request)
		if err != nil || c.verifyPrevious(v, o, r.Previous, &want) != nil {
			return empty, ErrTransfer
		}
	}
	if r != want {
		return empty, ErrTransfer
	}
	if again, err := c.readProposal(v.dir, request); err != nil || again != want || ctx.Err() != nil {
		return empty, ErrTransfer
	}
	return want.proposal(), nil
}

// A withdrawal remains present under the original request name. Do not
// require an available peer, a healthy disk or a working native driver to
// withdraw consent. The caller must check the local administrator again
// inside the short directory lock. It must never enter the ledger here.
func (c *StoppedCatalog) WithdrawProposal(ctx context.Context, request string, active func() bool) error {
	if c == nil || ctx.Err() != nil || !canonical(request) || !c.layout.valid() || active == nil || !active() {
		return ErrTransfer
	}
	v, err := c.system.openVault(c.layout, c.base)
	if err != nil {
		return ErrTransfer
	}
	defer v.dir.Close()
	if unix.Flock(int(v.dir.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return ErrTransfer
	}
	got, err := c.readProposal(v.dir, request)
	if err != nil || ctx.Err() != nil || !active() {
		return ErrTransfer
	}
	closed := recordedProposal{Request: request, Withdrawn: true}
	if got != closed {
		if got.Withdrawn || c.records().publishRecord(ctx, v.dir, proposalName(request), proposalProtocol, closed, true) != nil {
			return ErrTransfer
		}
	}
	again, err := c.readProposal(v.dir, request)
	if err != nil || again != closed || v.dir.Sync() != nil || ctx.Err() != nil {
		return ErrTransfer
	}
	return nil
}

// Before granting local permission check the actual owner and reservation,
// or the receiving slot and previous transfer. Never create ownership here.
func (x stoppedSelection) canPropose(v vault) error {
	e := x.endpoint
	if !e.sending {
		if prior := e.prior; prior != (migration.Grant{}) && (prior.Destination != e.intent.Source ||
			prior.Source != e.intent.Destination || prior.Epoch+1 != e.intent.Epoch || prior.Transaction == e.intent.Transaction) {
			return ErrTransfer
		}
		return x.beforeTransfer(v, func() error { return nil })
	}
	guard, err := x.source.guardAt(v)
	if err != nil || guard.CheckStoppedIntent(e.intent) != nil {
		return ErrTransfer
	}
	return nil
}

func (src StoppedSource) guardAt(v vault) (migration.VMGuard, error) {
	src.ledger.Dir = v.path()
	current, err := src.d.inspect(src.a, src.sys)
	if err != nil {
		return migration.VMGuard{}, ErrTransfer
	}
	return src.approved.Guard(src.ledger, src.intent.Workload, current)
}

// RecordProposal is for one verified local administrator action. Even a
// successful record does not fence, copy, prepare or launch a guest.
// The host interlock must return successfully before anything is published.
func (c *StoppedCatalog) RecordProposal(ctx context.Context, state, principal string, p StoppedProposal, native NativeExclusion, active func() bool) error {
	return c.recordProposal(ctx, state, principal, p, native, active, nil)
}

func (c *StoppedCatalog) recordProposal(ctx context.Context, state, principal string, p StoppedProposal, native NativeExclusion, active func() bool, prior *StoppedOrder) error {
	if c == nil || native == nil || active == nil || ctx.Err() != nil || !active() || !c.layout.valid() {
		return ErrTransfer
	}
	record, err := c.bindProposal(state, principal, p)
	if err != nil {
		return ErrTransfer
	}
	x, err := c.enrolled(p.Intent)
	if err != nil {
		return ErrTransfer
	}
	var next StoppedOrder
	if prior != nil {
		next = *prior
		next.Request = p.Request
		record.Previous, record.Reference = prior.Request, prior.Reference()
	}
	verify := func(v vault) error {
		if ctx.Err() != nil || !active() {
			return ErrTransfer
		}
		fresh, err := c.bindProposal(state, principal, p)
		if err != nil {
			return ErrTransfer
		}
		if prior != nil {
			if c.verifyPrevious(v, next, prior.Request, &fresh) != nil || x.checkRecovery(ctx, v, next) != nil {
				return ErrTransfer
			}
		} else if x.canPropose(v) != nil {
			return ErrTransfer
		}
		if fresh != record || ctx.Err() != nil || !active() {
			return ErrTransfer
		}
		return nil
	}
	calls := 0
	passed := false
	err = native.WithStopped(ctx, c.locations[p.Intent.Workload].Approval, func() error {
		calls++
		if calls != 1 {
			return ErrTransfer
		}
		v, err := c.system.openVault(c.layout, c.base)
		if err != nil {
			return ErrTransfer
		}
		defer v.dir.Close()
		err = verify(v)
		passed = err == nil
		return err
	})
	if err != nil || calls != 1 || !passed || ctx.Err() != nil || !active() {
		return ErrTransfer
	}
	v, err := c.system.openVault(c.layout, c.base)
	if err != nil {
		return ErrTransfer
	}
	defer v.dir.Close()
	if unix.Flock(int(v.dir.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil || verify(v) != nil {
		return ErrTransfer
	}
	if prior != nil && c.saveRecovery(ctx, v, next, record) != nil {
		return ErrTransfer
	}
	if !active() || c.records().publishRecord(ctx, v.dir, proposalName(p.Request), proposalProtocol, record, false) != nil {
		return ErrTransfer
	}
	if stored, err := c.readProposal(v.dir, p.Request); err != nil || stored != record {
		return ErrTransfer
	}
	got, err := c.ApprovedProposal(ctx, state, p.Request, principal)
	if err != nil || got != p || !active() {
		return ErrTransfer
	}
	return nil
}
