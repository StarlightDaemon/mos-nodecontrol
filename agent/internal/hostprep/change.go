package hostprep

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"

	"github.com/google/uuid"
)

type State string

const (
	Reviewing  State = "reserved"
	Applying   State = "applying"
	Confirming State = "confirming"
	Inspect    State = "needs-inspection"
	Applied    State = "verified"
	Restored   State = "restored"
	Cancelled  State = "cancelled"
)

var (
	ErrBusy      = errors.New("finish or inspect the pending operation before changing this server")
	ErrJournal   = errors.New("the local host change record cannot be verified")
	ErrChanged   = errors.New("the host review changed or expired. Review the host again")
	ErrUncertain = errors.New("the outcome is unconfirmed. Inspect the recorded operation before changing this host again")
	actorName    = regexp.MustCompile(`^mos-admin(/[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}|-[0-9a-f]{16})$`)
)

// Receipt is local. It has no reusable approval, session, native output,
// network address, disk identifier or path. Target binds the requested
// result and Proof also binds the boot and the original observations.
type Receipt struct {
	ID          string
	Node        string
	Actor       string
	Operation   Operation
	Proof       string
	Target      string
	RequiredMiB uint64
	State       State
}

func (r Receipt) Valid() bool {
	if !canonicalID(r.ID) || !canonicalID(r.Node) || !actorName.MatchString(r.Actor) || !validDigest(r.Proof) || !validDigest(r.Target) {
		return false
	}
	switch r.Operation {
	case Bridge, UntaggedBridge:
		if r.RequiredMiB != 0 {
			return false
		}
	case Mount, Create:
		if r.RequiredMiB == 0 || r.RequiredMiB > 1<<40 {
			return false
		}
	default:
		return false
	}
	return r.Final() || r.State == Reviewing || r.State == Applying || r.State == Confirming && r.Operation.IsBridge() || r.State == Inspect
}

func (r Receipt) Final() bool {
	return r.State == Applied || r.State == Cancelled || r.State == Restored
}

func (r Receipt) Allows(to State) bool {
	if !r.Valid() {
		return false
	}
	switch r.State {
	case Reviewing:
		return to == Applying || to == Cancelled
	case Applying:
		return to == Inspect || to == Restored || to == Applied && !r.Operation.IsBridge() || to == Confirming && r.Operation.IsBridge()
	case Confirming:
		return to == Applied || to == Restored
	case Inspect:
		return to == Restored || to == Applied && !r.Operation.IsBridge()
	}
	return false
}

// A durable reservation excludes every other host change. A transition
// compares the complete previous record, including its state. No host
// call runs in a database transaction.
type Journal interface {
	ReserveHost(ctx context.Context, change Receipt, previous string) error
	LatestHost(context.Context) (Receipt, error)
	AdvanceHost(context.Context, Receipt, State) error
}

// Only a locally qualified provider can implement a change. It must claim
// the operation ID, recheck the binding at the native mutation boundary and
// arm independent network rollback before any disruptive step. Observe and
// InspectHost are read-only. ConfirmNetwork may confirm only its own change.
type Driver interface {
	Observe(context.Context, Request) (Facts, error)
	ApplyHost(context.Context, Receipt, Request) error
	InspectHost(context.Context, Receipt) (Result, error)
	ConfirmNetwork(context.Context, Receipt) error
}

type Engine struct {
	Journal Journal
	Driver  Driver
	// Revalidate the same local login after native observations and
	// immediately before each external effect. Never save the credential.
	Current func(context.Context, string) bool
}

func (e Engine) current(ctx context.Context, actor string) bool {
	return ctx.Err() == nil && e.Current != nil && e.Current(ctx, actor) && ctx.Err() == nil
}

// The provider derives Target from the observed hardware and effect. A
// matching RPC status code, a pending mount, or a reachable management
// interface alone is insufficient.
type Result struct {
	ID, Node, Target                                  string
	Settled, OriginalRestored, NoEffect, Confirmed    bool
	Management, Peer, Storage, Segment, RollbackArmed bool
	Registered, MountedExt4, Writable                 bool
	FreeMiB                                           uint64
	Pool                                              *MountedPool `json:"-"`
}

func Target(r Request, identity string) string {
	if !r.Valid() || r.Operation == Mount || (r.Operation.IsBridge() && !validMAC(identity)) || (!r.Operation.IsBridge() && !validWWN(identity)) {
		return ""
	}
	raw, err := json.Marshal(struct {
		Request  Request
		Identity string
	}{r, identity})
	if err != nil {
		return ""
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

func (v Result) matches(r Receipt) bool {
	if v.ID != r.ID || v.Node != r.Node || v.Target != r.Target {
		return false
	}
	// A reply that mixes effects is ambiguous even with the right IDs.
	// Reject it before confirmation can disarm network rollback.
	if r.Operation.IsBridge() {
		return !v.Registered && !v.MountedExt4 && !v.Writable && v.FreeMiB == 0 && v.Pool == nil
	}
	return !v.Management && !v.Peer && !v.Storage && !v.Segment && !v.RollbackArmed && !v.Confirmed &&
		(r.Operation == Mount || r.Operation == Create && v.Pool == nil)
}
func (v Result) networkOK() bool { return v.Management && v.Peer && v.Storage && v.Segment }

func (v Result) readyToConfirm(r Receipt) bool {
	return r.Operation.IsBridge() && !v.Settled && !v.Confirmed && v.RollbackArmed &&
		!v.OriginalRestored && !v.NoEffect && v.matches(r) && v.networkOK()
}

func (v Result) outcome(r Receipt) State {
	if !v.matches(r) || !v.Settled || v.RollbackArmed {
		return Inspect
	}
	if v.OriginalRestored || v.NoEffect {
		// A filesystem format cannot be rolled back. Only affirmative
		// evidence that initialization never began can clear this case.
		if v.Confirmed || v.Pool != nil || v.NoEffect && v.OriginalRestored ||
			r.Operation.IsBridge() && !v.networkOK() || r.Operation == Create && !v.NoEffect ||
			!r.Operation.IsBridge() && (v.Registered || v.MountedExt4 || v.Writable || v.FreeMiB != 0) {
			return Inspect
		}
		return Restored
	}
	if r.Operation.IsBridge() {
		if v.networkOK() && v.Confirmed && r.State == Confirming {
			return Applied
		}
	} else if !v.Confirmed && v.Registered && v.MountedExt4 && v.Writable && v.FreeMiB >= r.RequiredMiB {
		if r.Operation == Mount && (v.Pool == nil || v.Pool.target != r.Target || v.Pool.FreeMiB() != v.FreeMiB) {
			return Inspect
		}
		return Applied
	}
	return Inspect
}

func (e Engine) advance(ctx context.Context, r Receipt, to State) (Receipt, error) {
	if !r.Allows(to) || e.Journal.AdvanceHost(ctx, r, to) != nil {
		return r, ErrJournal
	}
	r.State = to
	return r, nil
}

// Submit consumes an already authorized local decision. The caller checks
// the fresh actor-specific review, including a second review for creation.
// Make the intent durable before the final preflight. Preserve unresolved
// records even if the client disappears or the process exits mid-call.
func (e Engine) Submit(ctx context.Context, node, actor string, req Request, proof, typedIdentity, previous string) (Receipt, error) {
	if e.Driver == nil || e.Journal == nil || !req.Valid() || !validDigest(proof) || !canonicalID(node) || !actorName.MatchString(actor) || !e.current(ctx, actor) {
		return Receipt{}, ErrChanged
	}
	read := func() (string, bool) {
		f, err := e.Driver.Observe(ctx, req)
		if err != nil || f.Node != node || ctx.Err() != nil {
			return "", false
		}
		view, p, err := Evaluate(req, f)
		if err != nil || p != proof || req.Operation == Create && typedIdentity != view.Identity || req.Operation != Create && typedIdentity != "" {
			return "", false
		}
		if req.Operation == Mount {
			target := MountTarget(req, f.Disk)
			return target, validDigest(target)
		}
		return Target(req, view.Identity), true
	}
	target, ok := read()
	if !ok {
		return Receipt{}, ErrChanged
	}
	r := Receipt{ID: uuid.NewString(), Node: node, Actor: actor, Operation: req.Operation, Proof: proof, Target: target, State: Reviewing}
	if req.Pool != nil {
		r.RequiredMiB = req.Pool.RequiredMiB
	}
	if !r.Valid() {
		return Receipt{}, ErrChanged
	}
	if err := e.Journal.ReserveHost(ctx, r, previous); err != nil {
		if errors.Is(err, ErrBusy) {
			return Receipt{}, ErrBusy
		}
		return Receipt{}, ErrJournal
	}
	if second, ok := read(); !ok || second != target || !e.current(ctx, actor) {
		r, err := e.advance(ctx, r, Cancelled)
		if err != nil {
			return r, err
		}
		return r, ErrChanged
	}
	r, err := e.advance(ctx, r, Applying)
	if err != nil {
		return r, err
	}
	if !e.current(ctx, actor) || e.Driver.ApplyHost(ctx, r, req) != nil {
		return e.uncertain(ctx, r)
	}
	v, err := e.Driver.InspectHost(ctx, r)
	if err != nil || ctx.Err() != nil {
		return e.uncertain(ctx, r)
	}
	if v.readyToConfirm(r) {
		if !e.current(ctx, actor) {
			return e.uncertain(ctx, r)
		}
		r, err = e.advance(ctx, r, Confirming)
		if err != nil {
			return r, err
		}
		if !e.current(ctx, actor) || e.Driver.ConfirmNetwork(ctx, r) != nil {
			return e.uncertain(ctx, r)
		}
		v, err = e.Driver.InspectHost(ctx, r)
		if err != nil || ctx.Err() != nil {
			return e.uncertain(ctx, r)
		}
	}
	return e.finish(ctx, r, v)
}

func (e Engine) uncertain(ctx context.Context, r Receipt) (Receipt, error) {
	// Preserve the distinction between an uncertain submission and a
	// lost confirmation reply. Only the latter can verify a bridge.
	if r.State != Inspect && r.State != Confirming && ctx.Err() == nil {
		var err error
		r, err = e.advance(ctx, r, Inspect)
		if err != nil {
			return r, err
		}
	}
	return r, ErrUncertain
}

func (e Engine) finish(ctx context.Context, r Receipt, v Result) (Receipt, error) {
	outcome := v.outcome(r)
	if outcome == Inspect {
		return e.uncertain(ctx, r)
	}
	return e.advance(ctx, r, outcome)
}

// Reconcile never applies, confirms or repeats anything on the host. It
// verifies only the exact last operation. If an unsubmitted reservation is
// cancelled its old submitter can no longer advance through the journal.
func (e Engine) Reconcile(ctx context.Context, node, id string) (Receipt, error) {
	if e.Driver == nil || e.Journal == nil || !canonicalID(id) || ctx.Err() != nil {
		return Receipt{}, ErrChanged
	}
	r, err := e.Journal.LatestHost(ctx)
	if err != nil || !r.Valid() || r.ID != id || r.Node != node {
		return Receipt{}, ErrJournal
	}
	if r.Final() {
		return r, nil
	}
	if r.State == Reviewing {
		return e.advance(ctx, r, Cancelled)
	}
	v, err := e.Driver.InspectHost(ctx, r)
	if err != nil || ctx.Err() != nil {
		return r, ErrUncertain
	}
	return e.finish(ctx, r, v)
}
