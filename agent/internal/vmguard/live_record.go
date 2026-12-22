package vmguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

const liveOrderProtocol = "nodecontrol/live-vm-local-order/1"

// Only private measurements go to the local order file. A worker must
// present its own task, principal, approved proposal and revision again.
type recordedLiveOrder struct{ From, To, Binding, Qualification string }

func (recordedLiveOrder) String() string     { return "[private live VM record]" }
func (r recordedLiveOrder) GoString() string { return r.String() }

type liveStorage struct {
	records    vmRecords
	store      decisionStore
	enrollment [32]byte
}

func (liveStorage) String() string     { return "[live VM approval storage]" }
func (s liveStorage) GoString() string { return s.String() }

// Reopen the local registration without requiring a running process or
// an empty file. An authorized worker must still be able to reconcile
// a handover after the original source exited or the receiver wrote data.
func (a LiveAgreement) storage() (liveStorage, error) {
	var none liveStorage
	if _, err := a.proposal.Digest(); err != nil || (a.sender == nil) == (a.receiver == nil) {
		return none, ErrTransfer
	}
	var c catalog
	var h launchHost
	var old [32]byte
	var entry object
	if s := a.sender; s != nil {
		h = s.host.host
		scope, err := h.scope()
		if err != nil {
			return none, ErrTransfer
		}
		defer scope.close()
		guest, _, err := scope.approved(s.name)
		if err != nil || guest.Workload != a.proposal.Intent.Workload || scope.catalog.Node != a.proposal.Intent.Source {
			return none, ErrTransfer
		}
		c = scope.catalog
		payload, err := c.encode()
		if err != nil {
			return none, ErrTransfer
		}
		entry, err = identify(int(scope.file.Fd()), false, uint64(len(payload)))
		if err != nil || scope.recheck() != nil {
			return none, ErrTransfer
		}
	} else {
		r := a.receiver
		h, c = r.host, r.layout
		if len(c.Guests) != 1 || c.Guests[0].Workload != a.proposal.Intent.Workload || c.Node != a.proposal.Intent.Destination {
			return none, ErrTransfer
		}
		if r.old != nil {
			old = r.old.Registration.binding
		}
	}
	if !c.valid() || c.Boot != h.boot {
		return none, ErrTransfer
	}
	v, err := h.system.openVault(c, h.pools)
	if err != nil {
		return none, ErrTransfer
	}
	defer v.dir.Close()
	store := decisionStore{dir: filepath.Join(h.pools, c.Pool, c.Anchor, "authority"), name: ".vm-" + a.proposal.Request + ".live-decision", sys: h.system}
	dir, root, err := store.open()
	if err != nil {
		return none, ErrTransfer
	}
	defer dir.Close()
	if !sameOpenFile(dir, v.dir) {
		return none, ErrTransfer
	}
	store.root = root
	raw, err := json.Marshal(struct {
		Registration catalog
		File         object
		Retained     [32]byte
	}{c, entry, old})
	if err != nil {
		return none, ErrTransfer
	}
	return liveStorage{vmRecords{c, h.system}, store, sha256.Sum256(raw)}, nil
}

func (a LiveAgreement) recordName() string {
	return ".vm-" + a.proposal.Request + ".live-order"
}

func (a LiveAgreement) snapshotLive(ctx context.Context, q LiveRequest, order migration.LiveOrder, s liveStorage) (recordedLiveOrder, [32]byte, error) {
	record, value, err := a.localDecision(ctx, q, order, s)
	if err != nil || a.binding.Check(ctx, a.links.peer.NodeID) != nil {
		return recordedLiveOrder{}, [32]byte{}, ErrTransfer
	}
	return record, value, nil
}

// Only a withdrawal can rely on the original qualification after losing
// the peer. Every positive decision requires snapshotLive.
func (a LiveAgreement) localDecision(ctx context.Context, q LiveRequest, order migration.LiveOrder, s liveStorage) (recordedLiveOrder, [32]byte, error) {
	var none recordedLiveOrder
	plan, err := order.Plan()
	if err != nil || a.qualification == ([32]byte{}) || order.Proposal != a.proposal || plan.Review != q.Review || !canonical(q.Task) || q.Active == nil ||
		!utf8.ValidString(q.Principal) || strings.TrimSpace(q.Principal) == "" || len(q.Principal) > 256 ||
		ctx.Err() != nil || q.Active(ctx, q.Task, q.Principal, order) != nil {
		return none, [32]byte{}, ErrTransfer
	}
	msg, err := json.Marshal(struct {
		Protocol, Task, Principal         string
		Review, Qualification, Enrollment [32]byte
		Directory                         object
	}{"nodecontrol/live-vm-permission/1", q.Task, q.Principal, q.Review, a.qualification, s.enrollment, s.store.root})
	if err != nil || ctx.Err() != nil {
		return none, [32]byte{}, ErrTransfer
	}
	value := sha256.Sum256(msg)
	record := recordedLiveOrder{hex.EncodeToString(order.From[:]), hex.EncodeToString(order.To[:]), hex.EncodeToString(value[:]), hex.EncodeToString(a.qualification[:])}
	return record, value, nil
}

func (a LiveAgreement) readLive(s liveStorage, dir *os.File) (migration.LiveOrder, recordedLiveOrder, error) {
	var record recordedLiveOrder
	if s.records.readRecord(dir, a.recordName(), liveOrderProtocol, &record) != nil {
		return migration.LiveOrder{}, recordedLiveOrder{}, ErrTransfer
	}
	from, ok := digest32(record.From)
	to, valid := digest32(record.To)
	if !ok || !valid {
		return migration.LiveOrder{}, recordedLiveOrder{}, ErrTransfer
	}
	return migration.LiveOrder{Proposal: a.proposal, From: from, To: to}, record, nil
}
