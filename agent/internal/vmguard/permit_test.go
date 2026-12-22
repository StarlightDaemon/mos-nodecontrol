package vmguard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/google/uuid"
)

type permittedMove struct {
	routeCase
	source, targetRequest StoppedRequest
	sendID, receiveID     [32]byte
}

func taskCheck(order StoppedOrder) func(context.Context, StoppedOrder) error {
	return func(ctx context.Context, current StoppedOrder) error {
		if current != order {
			return ErrTransfer
		}
		return ctx.Err()
	}
}

func permissionCase(t *testing.T, from string) permittedMove {
	t.Helper()
	x := newRoute(t)
	initiator := x.owner.Node
	switch from {
	case "destination":
		initiator = x.receiver.Node
	case "dashboard":
		_, _, c := testMember(t)
		initiator = c.NodeID
		pairMember(t, x.send.StateDir, c, 3)
		pairMember(t, x.receiveReview.StateDir, c, 3)
	case "source":
	default:
		t.Fatal("unknown initiator")
	}
	return x.orderFor(t, initiator)
}

func (x routeCase) orderFor(t *testing.T, initiator string) permittedMove {
	t.Helper()
	a, err := x.stopped().Placement(x.offer)
	must(t, err)
	b, err := x.target.Placement(x.offer)
	must(t, err)
	o := StoppedOrder{uuid.NewString(), initiator, x.offer, a, b}
	left := StoppedRequest{1, x.send.StateDir, "private test principal", o, taskCheck(o)}
	right := left
	right.StateDir = x.receiveReview.StateDir
	return permittedMove{routeCase: x, source: left, targetRequest: right}
}

func (p *permittedMove) confirm(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	a, err := p.stopped().ReviewStopped(ctx, p.source)
	must(t, err)
	b, err := p.target.ReviewStopped(ctx, p.targetRequest)
	must(t, err)
	p.sendID, err = a.Confirm(ctx, p.source)
	must(t, err)
	p.receiveID, err = b.Confirm(ctx, p.targetRequest)
	must(t, err)
	if p.sendID == p.receiveID || p.sendID == ([32]byte{}) || p.receiveID == ([32]byte{}) {
		t.Fatal("missing distinct decisions")
	}
}

func (p permittedMove) transfer(t *testing.T, success bool, cut int) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	a, b := net.Pipe()
	left, right := &captureConn{Conn: a, cut: cut}, &captureConn{Conn: b}
	done := make(chan error, 1)
	go func() { done <- p.target.ReceiveStopped(ctx, right, p.targetRequest, p.receiveID, p.receiving) }()
	sent := p.stopped().SendStopped(ctx, left, p.source, p.sendID, p.sending)
	got := <-done
	if success && (sent != nil || got != nil) || !success && (sent != ErrTransfer || got != ErrTransfer) || ctx.Err() != nil {
		t.Fatalf("expected success %v, got source %v destination %v timeout %v", success, sent, got, ctx.Err())
	}
	for _, wire := range [][]byte{left.Bytes(), right.Bytes()} {
		for _, v := range []string{p.source.Principal, p.source.Order.Request, p.offer.Manifest.SHA256, p.src.d.disk, p.dst.d.disk, "private-disk-marker"} {
			if bytes.Contains(wire, []byte(v)) {
				t.Fatal("unprotected data on wire")
			}
		}
	}
	return left.Len()
}

func TestStoppedPermitResumeAtBothEnds(t *testing.T) {
	for _, from := range []string{"source", "destination", "dashboard"} {
		t.Run(from, func(t *testing.T) {
			p := permissionCase(t, from)
			p.transfer(t, false, 0)
			p.positions(t, "fenced", "")
			p.confirm(t)
			p.transfer(t, false, 400000)
			p.positions(t, "fenced", "")
			partial, err := os.ReadFile(p.path())
			must(t, err)
			if len(partial) < 200000 || !bytes.Equal(partial, p.data[:len(partial)]) {
				t.Fatal("lost prefix")
			}
			// Rebuild fresh local state using only the exact, previously
			// authorized request, independent local observations and saved IDs.
			p.approved = p.src.read(t)
			p.target.Slot = p.vacantSlot(t)
			p.source.Authorize = taskCheck(p.source.Order)
			p.targetRequest.Authorize = taskCheck(p.targetRequest.Order)
			if p.transfer(t, true, 0) >= len(p.data)-len(partial)/2 {
				t.Fatal("disk copied from zero")
			}
			p.positions(t, "transferred", "owner")
			data, err := os.ReadFile(p.dst.d.disk)
			must(t, err)
			if !bytes.Equal(data, p.data) {
				t.Fatal("disk mismatch")
			}
			if p.transfer(t, true, 0) >= len(p.data)/2 {
				t.Fatal("committed source sent disk")
			}
		})
	}
}

func TestStoppedPermitConsumesReviewAndWithdraws(t *testing.T) {
	p := permissionCase(t, "dashboard")
	ctx := t.Context()
	a, err := p.stopped().ReviewStopped(ctx, p.source)
	must(t, err)
	other, err := p.stopped().ReviewStopped(ctx, p.source)
	must(t, err)
	clone := a
	p.sendID, err = a.Confirm(ctx, p.source)
	must(t, err)
	for _, stale := range []StoppedReview{clone, other, {}} {
		if id, err := stale.Confirm(ctx, p.source); err != ErrTransfer || id != ([32]byte{}) {
			t.Fatal("reused or stale approval")
		}
	}
	old, err := p.stopped().endpoint().resume(ctx, p.source, p.sendID)
	must(t, err)
	must(t, old.check(ctx, p.receiver.Node))
	oldID := p.sendID
	waiting, err := p.stopped().ReviewStopped(ctx, p.source)
	must(t, err)
	must(t, a.Withdraw(oldID))
	if old.check(ctx, p.receiver.Node) == nil {
		t.Fatal("withdrawal ignored by active connection")
	}
	if _, err = waiting.Confirm(ctx, p.source); err == nil {
		t.Fatal("stale review survived withdrawal")
	}
	p.confirm(t)
	if p.sendID == oldID || a.Withdraw(oldID) == nil {
		t.Fatal("stale revision revoked a newer approval")
	}
	if _, err = p.stopped().endpoint().resume(ctx, p.source, oldID); err == nil {
		t.Fatal("old task resumed")
	}
	p.transfer(t, true, 0)
	p.positions(t, "transferred", "owner")
}

func TestStoppedPermitRefusesChangedAuthority(t *testing.T) {
	for _, reason := range []string{"request", "initiator", "actor", "target", "source", "offer", "peer", "revoked", "regranted", "absent", "changed-node", "locked", "other-receipt", "cancelled"} {
		t.Run(reason, func(t *testing.T) {
			p := permissionCase(t, "dashboard")
			p.confirm(t)
			q := &p.targetRequest
			switch reason {
			case "request":
				q.Order.Request = uuid.NewString()
			case "initiator":
				q.Order.Initiator = p.receiver.Node
			case "actor":
				q.Principal = "someone else"
			case "target":
				q.Order.To[1] ^= 1
			case "source":
				q.Order.From[1] ^= 1
			case "offer":
				q.Order.Offer.Manifest.Length++
			case "peer":
				allowMove(t, q.StateDir, p.owner.Node)
			case "revoked", "regranted":
				access, err := federation.AccessFor(q.StateDir, q.Order.Initiator)
				must(t, err)
				access.Allow.Workloads = false
				must(t, federation.SetAccess(q.StateDir, access))
				if reason == "regranted" {
					allowMove(t, q.StateDir, q.Order.Initiator)
				}
			case "absent":
				p.receiveID = [32]byte{}
			case "changed-node":
				q.StateDir = p.source.StateDir
			case "other-receipt":
				p.receiveID = p.sendID
			}
			q.Authorize = taskCheck(q.Order)
			if reason == "locked" {
				q.Authorize = nil
			}
			if reason == "cancelled" {
				q.Authorize = func(context.Context, StoppedOrder) error { return context.Canceled }
			}
			if p.transfer(t, false, 0) > len(p.data)/2 {
				t.Fatal("stale authorization exposed data")
			}
			p.positions(t, "fenced", "")
			if _, err := os.Lstat(p.path()); !os.IsNotExist(err) {
				t.Fatal("staged without approval")
			}
		})
	}
}

func TestStoppedPermitRequiresBoundedConnectionBeforeCheckingControl(t *testing.T) {
	p := permissionCase(t, "source")
	p.confirm(t)
	q := p.source
	q.Authorize = func(context.Context, StoppedOrder) error {
		t.Fatal("invoked session check without a bounded connection")
		return ErrTransfer
	}
	a, b := net.Pipe()
	defer b.Close()
	if err := p.stopped().SendStopped(context.Background(), a, q, p.sendID, p.sending); err != ErrTransfer {
		t.Fatal("unbounded operation")
	}
	// A closed net.Pipe reports a closed peer to SetDeadline. A failed
	// connection must be consumed even before the first TLS frame.
	if err := b.SetWriteDeadline(time.Now().Add(time.Second)); err == nil {
		t.Fatal("rejected connection remained open")
	}
	for _, principal := range []string{"", "  ", "\xff", strings.Repeat("x", 257)} {
		q = p.source
		q.Principal = principal
		if _, err := p.stopped().ReviewStopped(t.Context(), q); err != ErrTransfer {
			t.Fatal("unverified principal")
		}
	}
}

func TestStoppedPermitFileIntegrityAndPrivacy(t *testing.T) {
	for _, why := range []string{"removed", "replaced", "altered", "short", "append", "hardlink", "symlink", "mode", "moved-directory"} {
		t.Run(why, func(t *testing.T) {
			p := permissionCase(t, "dashboard")
			ctx := t.Context()
			p.confirm(t)
			r, err := p.stopped().ReviewStopped(ctx, p.source)
			must(t, err)
			root := p.owner.Dir
			path := filepath.Join(root, r.snapshot.store.name)
			st, err := os.Stat(path)
			must(t, err)
			raw, err := os.ReadFile(path)
			must(t, err)
			if st.Mode().Perm() != 0600 || len(raw) != 64 {
				t.Fatal("unexpected decision file")
			}
			for _, value := range []any{p.source, p.source.Order, r, r.snapshot.store} {
				b, err := json.Marshal(value)
				must(t, err)
				if string(b) != "{}" {
					t.Fatal("private data serialized")
				}
				preview := fmt.Sprintf("%v %+v %#v", value, value, value)
				for _, item := range []string{p.src.d.disk, p.intent.Transaction, p.source.Principal, p.source.Order.Initiator, p.send.Access.Review, p.offer.Manifest.SHA256} {
					if strings.Contains(preview, item) || bytes.Contains(raw, []byte(item)) {
						t.Fatal("decision disclosed private data")
					}
				}
			}
			switch why {
			case "removed":
				must(t, os.Remove(path))
			case "replaced":
				must(t, os.Rename(path, path+".before"))
				must(t, os.WriteFile(path, raw, 0600))
			case "altered":
				raw[7] ^= 1
				must(t, os.WriteFile(path, raw, 0600))
			case "short":
				must(t, os.Truncate(path, 61))
			case "append":
				must(t, os.WriteFile(path, append(raw, 0), 0600))
			case "hardlink":
				must(t, os.Link(path, path+".other"))
			case "symlink":
				must(t, os.Rename(path, path+".other"))
				must(t, os.Symlink(path+".other", path))
			case "mode":
				must(t, os.Chmod(path, 0644))
			case "moved-directory":
				must(t, os.Rename(root, root+".before"))
				must(t, os.Mkdir(root, 0700))
				must(t, os.Rename(filepath.Join(root+".before", r.snapshot.store.name), path))
			}
			if _, err = p.stopped().endpoint().resume(ctx, p.source, p.sendID); err != ErrTransfer {
				t.Fatal("unsafe decision accepted")
			}
			if _, err = r.Confirm(ctx, p.source); err != ErrTransfer {
				t.Fatal("refreshed a changed decision")
			}
		})
	}
}
