package control

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/google/uuid"
)

// The simulated block layer can change while a signed RPC is in flight.
type testLXCStorage struct {
	direct, unknown, stateDirect atomic.Bool
}

func protectLXC(n testPeer) *testLXCStorage {
	f := new(testLXCStorage)
	n.s.protection.check = func(ctx context.Context, table, pool, dir string) mos.Protection {
		switch {
		case ctx.Err() != nil || table != n.s.Config.MountInfoPath || f.unknown.Load():
			return mos.UnknownProtection
		case dir == n.s.Config.StateDir && pool == n.s.Config.StatePoolRoot():
			if f.stateDirect.Load() {
				return mos.DirectDevice
			}
		case pool == n.s.Config.PoolMountPath() && dir == "":
			if f.direct.Load() {
				return mos.DirectDevice
			}
		default:
			return mos.UnknownProtection
		}
		return mos.ActiveLUKS2
	}
	return f
}

func TestProtectedLXCReviewAndReturn(t *testing.T) {
	a, b, c, q := networkPeers(t)
	af, bf := protectLXC(a), protectLXC(b)
	uid := sourceWorkload(a.id.NodeID, q.Name)
	for _, f := range []*testLXCStorage{af, bf} {
		for _, flag := range []*atomic.Bool{&f.unknown, &f.stateDirect} {
			flag.Store(true)
			p, err := runReviewTask(t, a, "admin", q)
			must(t, err)
			if p.Ready || p.Blocked == "" || p.ReviewID != "" {
				t.Fatal("unsafe plan", p.Blocked)
			}
			flag.Store(false)
		}
	}
	bf.direct.Store(true)
	p, err := runReviewTask(t, a, "admin", q)
	must(t, err)
	if p.Ready || !strings.Contains(p.Blocked, "LUKS2") || p.ReviewID != "" {
		t.Fatal("unencrypted destination", p.Blocked)
	}
	bf.direct.Store(false)
	move := confirmReview(t, a, "admin", q)
	af.direct.Store(true)
	if _, err := runReviewTask(t, a, "admin", move); err == nil {
		t.Fatal("stale plan accepted")
	}
	af.direct.Store(false)
	move = confirmReview(t, a, "admin", q)
	_, err = runReviewTask(t, a, "admin", move)
	must(t, err)
	onlyOwner(t, uid, b, a, b, c)
	checkNetwork(t, b, "br9")
	_, g, err := b.s.ledger().Observation(uid)
	must(t, err)
	if !g.ProtectedLXC || g.KeepStopped {
		t.Fatal("protected intent missing")
	}
	mappedHost(t, a, "br0", 10, 42, 1500, false)
	mappedHost(t, b, "br9", 20, 42, 1500, true)
	q.Node, q.Destination = b.id.NodeID, a.id.NodeID
	bf.direct.Store(true)
	p, err = runReviewTask(t, b, "admin", q)
	must(t, err)
	if p.Ready || p.Blocked == "" || p.ReviewID != "" {
		t.Fatal("lost previous requirement on return")
	}
	bf.direct.Store(false)
	back := confirmReview(t, b, "admin", q)
	_, err = runReviewTask(t, b, "admin", back)
	must(t, err)
	onlyOwner(t, uid, a, a, b, c)
	checkNetwork(t, a, "br0")
}

func TestProtectedLXCWire(t *testing.T) {
	a, b, _, q := networkPeers(t)
	protected := migration.Grant{ProtectedLXC: true}
	if path := networkPath("verify-activation", &protected); path != "protected-verify-activation" || !signedOnly[path] {
		t.Fatal("retention must verify the same protected grant")
	}
	for _, seg := range []*networkSegment{nil, {"office", 1500, 42}} {
		for _, path := range []string{"plan-facts", "placement", "preflight", "plan-placement", "prepare", "commit"} {
			g := migration.Grant{ProtectedLXC: true}
			var req any = offer{Grant: g, Segment: seg}
			switch path {
			case "plan-facts":
				req = planAsk{ProtectedLXC: true, Kind: "lxc", Name: q.Name, Segment: seg, Guest: migration.Guest{Kind: "lxc", Name: q.Name, Network: "br0"}}
			case "placement":
				req = lxcPlacement{ProtectedLXC: true, Segment: seg}
			}
			mapped := networkPath(path, req)
			want := "protected-" + path
			old := path
			if seg != nil {
				want = "network-" + want
				old = "network-" + old
			}
			if mapped != want || !signedOnly[mapped] {
				t.Fatal("missing signed route", path)
			}
			raw, err := json.Marshal(req)
			must(t, err)
			if code, _ := deliverMethod(b, "POST", a.id.NodeID, old, raw, signAs(t, a, b, "POST", old, raw)); code != 409 {
				t.Fatal("accepted wrong route", code, old)
			}
			if code, _ := deliverMethod(b, "POST", a.id.NodeID, mapped, raw, ""); code == 200 {
				t.Fatal("unsigned", path)
			}
		}
	}
	if !errors.Is(networkAnswer(planAsk{ProtectedLXC: true}, planFacts{}), errDestinationProtection) {
		t.Fatal("missing acknowledgement")
	}
}

func TestProtectedLXCBatch(t *testing.T) {
	for _, change := range []string{"source", "destination", "preflight", "none"} {
		t.Run(change, func(t *testing.T) {
			a, b, c, q := networkPeers(t)
			af, bf := protectLXC(a), protectLXC(b)
			ctx := t.Context()
			progress := func(int, string) error { return nil }
			q.Operation, q.Memory, q.Archive, q.Expanded = "prepare-lxc", 256, 1024, 2048
			must(t, a.s.prepareLXC(ctx, q, progress))
			uid := sourceWorkload(a.id.NodeID, q.Name)
			txn := uuid.NewString()
			var batch evacuationCheck
			_, err := a.s.previewPlacement(ctx, Command{Workload: uid, Destination: q.Destination}, txn, &migration.Reservations{}, &batch)
			must(t, err)
			if !batch.grant.ProtectedLXC {
				t.Fatal("unprotected batch")
			}
			switch change {
			case "source":
				af.direct.Store(true)
			case "destination":
				bf.direct.Store(true)
			case "preflight":
				old := b.s.native
				b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
					err := old(r, op, g, out)
					if op == "target-check" {
						af.stateDirect.Store(true)
					}
					return err
				}
			}
			err = a.s.moveFor(ctx, uid, q.Destination, txn, moveExpectation{batch: &batch}, progress)
			if change == "none" {
				must(t, err)
				onlyOwner(t, uid, b, a, b, c)
				return
			}
			if err == nil {
				t.Fatal("stale batch")
			}
			onlyOwner(t, uid, a, a, b, c)
			checkNetwork(t, a, "br0")
		})
	}
}

func TestProtectedLXCInterruption(t *testing.T) {
	for _, stage := range []string{"preflight", "export", "prepared", "commit", "activation"} {
		t.Run(stage, func(t *testing.T) {
			a, b, c := againHosts(t)
			af, bf := protectLXC(a), protectLXC(b)
			stoppedFixture(a)
			ctx := t.Context()
			uid := sourceWorkload(a.id.NodeID, "guest")
			q := Command{Node: a.id.NodeID, Operation: "prepare-lxc", Kind: "lxc", Name: "guest", Destination: b.id.NodeID, Memory: 256, Archive: 1024, Expanded: 2048}
			var installs atomic.Int32
			old := b.s.native
			b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
				if op == "activate" {
					if !g.ProtectedLXC || !g.KeepStopped {
						return errors.New("wrong stopped grant")
					}
					if installs.Add(1) == 1 && stage == "activation" {
						bf.direct.Store(true)
						return errors.New("test interrupted stopped installation")
					}
				}
				err := old(r, op, g, out)
				if op == "target-check" && stage == "preflight" {
					bf.direct.Store(true)
				}
				if op == "prepare" && stage == "prepared" {
					af.unknown.Store(true)
				}
				return err
			}
			progress := func(n int, _ string) error {
				if n == 50 && stage == "export" {
					bf.direct.Store(true)
				}
				if n == 85 && stage == "commit" {
					bf.stateDirect.Store(true)
				}
				return nil
			}
			must(t, a.s.prepareLXC(ctx, q, progress))
			txn := uuid.NewString()
			if err := a.s.move(ctx, uid, b.id.NodeID, txn, progress); err == nil {
				t.Fatal("lost protection")
			}
			phase, g, err := a.s.ledger().Observation(uid)
			must(t, err)
			if stage == "preflight" {
				if phase != "owner" || installs.Load() != 0 {
					t.Fatal("source stopped")
				}
				onlyOwner(t, uid, a, a, b, c)
				return
			}
			expected := "fenced"
			if stage == "commit" || stage == "activation" {
				expected = "relinquished"
			}
			if phase != expected || !g.ProtectedLXC || !g.KeepStopped || a.s.ledger().MayStart(uid) {
				t.Fatal("lost durable intent", phase)
			}
			if stage != "activation" && (b.s.ledger().MayStart(uid) || installs.Load() != 0) {
				t.Fatal("premature accept")
			}
			before := installs.Load()
			retry := Command{Node: a.id.NodeID, Operation: "resume-move", Workload: uid, Destination: q.Destination, Transaction: txn}
			if _, err = runReviewTask(t, a, "admin", retry); err == nil || installs.Load() != before {
				t.Fatal("unsafe retry")
			}
			af.unknown.Store(false)
			bf.direct.Store(false)
			bf.stateDirect.Store(false)
			_, err = runReviewTask(t, a, "admin", retry)
			must(t, err)
			if installs.Load() != before+1 {
				t.Fatal("no completed installation")
			}
			onlyOwner(t, uid, b, a, b, c)
			_, g, err = b.s.ledger().Observation(uid)
			must(t, err)
			if !g.ProtectedLXC || !g.KeepStopped || g.Transaction != txn {
				t.Fatal("resume changed grant")
			}
		})
	}
}

func TestProtectedLXCPreparationIsDurable(t *testing.T) {
	a, b, c := againHosts(t)
	ctx := t.Context()
	af, bf := protectLXC(a), protectLXC(b)
	progress := func(int, string) error { return nil }
	q := Command{Node: a.id.NodeID, Operation: "prepare-lxc", Kind: "lxc", Name: "guest", Destination: b.id.NodeID, Memory: 256, Archive: 1024, Expanded: 2048}
	uid := sourceWorkload(a.id.NodeID, q.Name)
	bf.direct.Store(true)
	if err := a.s.prepareLXC(ctx, q, progress); err == nil || !strings.Contains(err.Error(), "LUKS2") {
		t.Fatalf("unprotected prep: %v", err)
	}
	ps, err := b.s.profiles()
	must(t, err)
	if len(ps) != 0 {
		t.Fatal("unsafe destination profile")
	}
	bf.direct.Store(false)
	must(t, a.s.prepareLXC(ctx, q, progress))
	for _, n := range []testPeer{a, b} {
		if !savedGuest(t, n).ProtectedLXC {
			t.Fatal("lost saved requirement")
		}
	}
	af.direct.Store(true)
	bf.direct.Store(true)
	if err := a.s.prepareLXC(ctx, q, progress); !errors.Is(err, errSourceProtection) {
		t.Fatal("unprotected registration", err)
	}
	if _, err := a.s.preview(ctx, Command{Workload: uid, Destination: q.Destination}, uuid.NewString(), nil); !errors.Is(err, errSourceProtection) {
		t.Fatal("unsafe preview", err)
	}
	if err := a.s.move(ctx, uid, q.Destination, uuid.NewString(), progress); !errors.Is(err, errSourceProtection) {
		t.Fatal("unsafe advanced move", err)
	}
	onlyOwner(t, uid, a, a, b, c)
	af.direct.Store(false)
	bf.direct.Store(false)
	advancedMove(t, a, b, 256, 1024, 2048)
	onlyOwner(t, uid, b, a, b, c)
}

func TestProtectedLXCUpgradeRequiresSameProfile(t *testing.T) {
	a, b, _ := againHosts(t)
	ctx := t.Context()
	q := Command{Node: a.id.NodeID, Operation: "prepare-lxc", Kind: "lxc", Name: "guest", Destination: b.id.NodeID, Memory: 256, Archive: 1024, Expanded: 2048}
	progress := func(int, string) error { return nil }
	must(t, a.s.prepareLXC(ctx, q, progress))
	protectLXC(a)
	protectLXC(b)
	q.Memory++
	if err := a.s.prepareLXC(ctx, q, progress); err == nil || savedGuest(t, a).ProtectedLXC {
		t.Fatal("changed budget accepted on upgrade")
	}
	q.Memory--
	must(t, a.s.prepareLXC(ctx, q, progress))
	if !savedGuest(t, a).ProtectedLXC || !savedGuest(t, b).ProtectedLXC {
		t.Fatal("failed to bind protection during identical preparation")
	}
}

func TestProtectedLXCKindAndState(t *testing.T) {
	a, b, _ := againHosts(t)
	protectLXC(a)
	protectLXC(b)
	if _, err := b.s.planFacts(t.Context(), a.id.NodeID, planAsk{Kind: "compose", Name: "web", ProtectedLXC: true, Guest: migration.Guest{Kind: "compose", Name: "web"}}); err == nil {
		t.Fatal("Compose accepted LXC claim")
	}
	a.s.protection.check = nil
	if _, err := a.s.transferProtection(t.Context(), nil); !errors.Is(err, errSourceProtection) {
		t.Fatal("unknown backing accepted", err)
	}
	if got := a.s.protectionCheck(t.Context(), "", a.s.Config.StateDir); got != mos.UnknownProtection {
		t.Fatal("absent state mount")
	}
}
