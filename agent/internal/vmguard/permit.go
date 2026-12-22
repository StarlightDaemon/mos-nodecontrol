package vmguard

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

// StoppedReview is a single local confirmation opportunity. Both endpoints
// evaluate the same authorized order. They can do so for a single action
// from a third dashboard without a second interactive login on either.
type StoppedReview struct {
	session  uint64
	endpoint stoppedEndpoint
	snapshot authoritySnapshot
	before   decision
	expires  time.Time
	used     *atomic.Bool
}

func (StoppedReview) String() string     { return "[pending stopped VM review]" }
func (r StoppedReview) GoString() string { return r.String() }

// A repeat request in a new unlock interval needs a new ticket.
func (r StoppedReview) SameSession(other StoppedReview) bool { return r.session == other.session }

type authoritySnapshot struct {
	store  decisionStore
	value  [32]byte
	access federation.LinkAccess
}

type participants struct {
	fingerprint      string
	peer, controller federation.LinkAccess
}

// Both the preliminary agreement and the later transfer decisions require
// the original link grants, including a third dashboard's separate grant.
func (e stoppedEndpoint) participants(dir, peer, actor string) (participants, error) {
	return vmParticipants(dir, e.ledger.Node, peer, actor)
}

func vmParticipants(dir, node, peer, actor string) (participants, error) {
	if dir == "" || !canonical(actor) || !canonical(node) || !canonical(peer) || peer == node {
		return participants{}, ErrTransfer
	}
	local, err := (federation.FileKeys{Dir: dir}).Public()
	if err != nil || local.NodeID != node {
		return participants{}, ErrTransfer
	}
	access, err := federation.AccessFor(dir, peer)
	if err != nil || !access.Allow.Workloads || access.Review == "" {
		return participants{}, ErrTransfer
	}
	var controller federation.LinkAccess
	if actor == peer {
		controller = access
	} else if actor != local.NodeID {
		controller, err = federation.AccessFor(dir, actor)
		if err != nil || !controller.Allow.Workloads || controller.Review == "" {
			return participants{}, ErrTransfer
		}
	}
	return participants{local.Fingerprint, access, controller}, nil
}

// A request ID alone cannot restore permission. Bind both link revisions,
// including an independent initiating link, to this boot, local identity,
// private directory and the two exact placements. The caller supplies the
// authenticated principal again from the trusted task on each invocation.
func (e stoppedEndpoint) snapshot(ctx context.Context, q StoppedRequest) (authoritySnapshot, error) {
	fail := authoritySnapshot{}
	if ctx.Err() != nil || q.StateDir == "" || strings.TrimSpace(q.Principal) == "" ||
		len(q.Principal) > 256 || !utf8.ValidString(q.Principal) || q.Authorize == nil || q.Authorize(ctx, q.Order) != nil {
		return fail, ErrTransfer
	}
	peer, err := e.validate(q.Order)
	if err != nil {
		return fail, ErrTransfer
	}
	links, err := e.participants(q.StateDir, peer, q.Order.Initiator)
	if err != nil {
		return fail, ErrTransfer
	}
	boot, err := smallProcessFile("/proc/sys/kernel/random/boot_id")
	boot = strings.TrimSpace(boot)
	if err != nil || !canonical(boot) {
		return fail, ErrTransfer
	}
	store := decisionStore{dir: e.ledger.Dir, name: ".vm-" + e.intent.Transaction + ".decision", sys: e.sys}
	dir, root, err := store.open()
	if err != nil {
		return fail, ErrTransfer
	}
	dir.Close()
	store.root = root
	msg, err := json.Marshal(struct {
		Protocol, Boot, Node, Identity, Principal string
		Order                                     [32]byte
		Peer, Controller                          federation.LinkAccess
		Directory                                 object
	}{"nodecontrol/stopped-vm-permission/1", boot, e.ledger.Node, links.fingerprint, q.Principal, q.Order.digest(), links.peer, links.controller, root})
	if err != nil || ctx.Err() != nil {
		return fail, ErrTransfer
	}
	return authoritySnapshot{store, sha256.Sum256(msg), links.peer}, nil
}

func (s StoppedSource) ReviewStopped(ctx context.Context, q StoppedRequest) (StoppedReview, error) {
	return s.endpoint().review(ctx, q)
}

func (t StoppedTarget) ReviewStopped(ctx context.Context, q StoppedRequest) (StoppedReview, error) {
	return t.endpoint().review(ctx, q)
}

func (e stoppedEndpoint) review(ctx context.Context, q StoppedRequest) (StoppedReview, error) {
	if q.Session == 0 {
		return StoppedReview{}, ErrTransfer
	}
	a, err := e.snapshot(ctx, q)
	if err != nil || !e.position(q.Order) {
		return StoppedReview{}, ErrTransfer
	}
	old, err := a.store.current()
	if err != nil {
		return StoppedReview{}, ErrTransfer
	}
	return StoppedReview{q.Session, e, a, old, time.Now().Add(5 * time.Minute), new(atomic.Bool)}, nil
}

// Recheck immediately before the coordinator sends either confirmation.
// It stores nothing and cannot consume or extend a review.
func (r StoppedReview) Recheck(ctx context.Context, q StoppedRequest) error {
	if r.used == nil || r.used.Load() || q.Session != r.session || !time.Now().Before(r.expires) {
		return ErrTransfer
	}
	fresh, err := r.endpoint.snapshot(ctx, q)
	if err != nil || fresh.value != r.snapshot.value || !r.endpoint.position(q.Order) {
		return ErrTransfer
	}
	old, err := fresh.store.current()
	if err != nil || old != r.before || !time.Now().Before(r.expires) || r.used.Load() || ctx.Err() != nil {
		return ErrTransfer
	}
	return nil
}

// Confirm consumes the review even if it fails. Persist the returned
// revision with the local task. It identifies one generation only and
// never grants access on its own. Reconfirming supersedes an old revision.
func (r StoppedReview) Confirm(ctx context.Context, q StoppedRequest) ([32]byte, error) {
	if r.used == nil || r.used.Swap(true) || q.Session != r.session || !time.Now().Before(r.expires) {
		return [32]byte{}, ErrTransfer
	}
	fresh, err := r.endpoint.snapshot(ctx, q)
	if err != nil || fresh.value != r.snapshot.value || !r.endpoint.position(q.Order) || !time.Now().Before(r.expires) || ctx.Err() != nil {
		return [32]byte{}, ErrTransfer
	}
	next, err := fresh.store.replace(r.before, fresh.value)
	if err != nil {
		return [32]byte{}, ErrTransfer
	}
	return next.revision, nil
}

// Withdraw is a local cancellation. An old job cannot revoke a newer
// approval. No guest, ownership or staging records are changed here.
func (r StoppedReview) Withdraw(revision [32]byte) error {
	if r.used == nil || revision == ([32]byte{}) {
		return ErrTransfer
	}
	_, err := r.snapshot.store.replace(decision{r.snapshot.value, revision}, [32]byte{})
	return err
}

// No path through the public stream methods accepts a caller-constructed
// review. A restart has to reconstruct the task and match its saved
// revision. Never reenter the ledger in the callback used under its locks.
func (e stoppedEndpoint) resume(ctx context.Context, q StoppedRequest, revision [32]byte) (stoppedChannel, error) {
	if revision == ([32]byte{}) {
		return stoppedChannel{}, ErrTransfer
	}
	a, err := e.snapshot(ctx, q)
	if err != nil || !e.position(q.Order) {
		return stoppedChannel{}, ErrTransfer
	}
	want := decision{a.value, revision}
	if got, err := a.store.current(); err != nil || got != want {
		return stoppedChannel{}, ErrTransfer
	}
	check := func(ctx context.Context, o DiskOffer) error {
		if o != q.Order.Offer {
			return ErrTransfer
		}
		now, err := e.snapshot(ctx, q)
		if err != nil || now.value != want.value {
			return ErrTransfer
		}
		if got, err := now.store.current(); err != nil || got != want || ctx.Err() != nil {
			return ErrTransfer
		}
		return nil
	}
	return stoppedChannel{q.StateDir, a.access, q.Order.Offer, check, q.Order.digest()}, nil
}

func (e stoppedEndpoint) connect(ctx context.Context, wire net.Conn, q StoppedRequest, revision [32]byte, native NativeExclusion, run func(context.Context, net.Conn, stoppedChannel, NativeExclusion) error) error {
	if wire == nil {
		return ErrTransfer
	}
	if deadline, ok := ctx.Deadline(); !ok || !deadline.After(time.Now()) || native == nil {
		wire.Close()
		return ErrTransfer
	}
	r, err := e.resume(ctx, q, revision)
	if err != nil {
		wire.Close()
		return ErrTransfer
	}
	return run(ctx, wire, r, native)
}

// CheckStopped verifies a saved decision before opening a relay. The
// stream methods repeat the check after waiting for the connection.
func (s StoppedSource) CheckStopped(ctx context.Context, q StoppedRequest, revision [32]byte) error {
	_, err := s.endpoint().resume(ctx, q, revision)
	return err
}

func (t StoppedTarget) CheckStopped(ctx context.Context, q StoppedRequest, revision [32]byte) error {
	_, err := t.endpoint().resume(ctx, q, revision)
	return err
}

// SendStopped consumes a bounded connection for this approved order. A
// refusal closes the connection and never clears the source fence.
func (s StoppedSource) SendStopped(ctx context.Context, wire net.Conn, q StoppedRequest, revision [32]byte, native NativeExclusion) error {
	return s.endpoint().connect(ctx, wire, q, revision, native, s.sendStopped)
}

// ReceiveStopped does not select a disk, acquire authority or start a VM
// based solely on a peer request. The registered local decision is required.
func (t StoppedTarget) ReceiveStopped(ctx context.Context, wire net.Conn, q StoppedRequest, revision [32]byte, native NativeExclusion) error {
	if t.Prior != nil {
		old := *t.Prior
		t.Prior = &old
	}
	return t.endpoint().connect(ctx, wire, q, revision, native, t.receiveStopped)
}
