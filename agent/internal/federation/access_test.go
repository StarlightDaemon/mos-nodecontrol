package federation

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/storage"
)

func linkReview(t *testing.T, dst, src *testNode) LinkAccess {
	t.Helper()
	a, err := AccessFor(dst.dir, src.id.NodeID)
	if err != nil || !a.valid(Peer{NodeID: src.id.NodeID, Fingerprint: src.id.Fingerprint}) {
		t.Fatalf("invalid link review: %v", err)
	}
	return a
}

// Hold a review while the second member declines the introduction. The
// original approval must fail both before and after a new direct pairing.
func TestAccessCannotCommitAfterIntroductionWithdrawal(t *testing.T) {
	a, b, c := newNode(t, 1), newNode(t, 2), newNode(t, 3)
	enroll(t, a, b, time.Now())
	reg := FileRegistry{Dir: b.dir}
	peer := Peer{NodeID: c.id.NodeID, Fingerprint: c.id.Fingerprint, Endpoint: c.endpoint, IntroducedBy: a.id.Fingerprint}
	if already, err := reg.AddIntroduced(peer, PairingWindowID(b.dir)); err != nil || already {
		t.Fatal("could not record the provisional introduction")
	}
	open := linkReview(t, b, c)
	open.Allow.Inventory = true
	if removed, err := reg.RemoveIntroduced(peer.Fingerprint, peer.NodeID, peer.IntroducedBy); err != nil || !removed {
		t.Fatal("could not withdraw introduction")
	}
	if SetAccess(b.dir, open) == nil {
		t.Fatal("a withdrawn link accepted a grant")
	}
	enroll(t, c, b, time.Now())
	if SetAccess(b.dir, open) == nil || linkReview(t, b, c).Allow != (Permissions{}) {
		t.Fatal("a new direct link inherited the old grant")
	}
}

func TestAccessNeverFollowsReenrollmentOrStaleDialog(t *testing.T) {
	a, b := newNode(t, 1), newNode(t, 2)
	now := time.Now()
	enroll(t, b, a, now)
	original := linkReview(t, a, b)
	if original.Allow != (Permissions{}) {
		t.Fatal("new peer received permissions")
	}
	for _, change := range []func(*LinkAccess){
		func(a *LinkAccess) { a.NodeID = "" },
		func(a *LinkAccess) { a.Fingerprint = "" },
		func(a *LinkAccess) { a.Review = "" },
		func(a *LinkAccess) { a.Allow.Workloads = true },
	} {
		bad := original
		change(&bad)
		if SetAccess(a.dir, bad) == nil {
			t.Fatal("accepted malformed access decision")
		}
	}
	selected := original
	selected.Allow = Permissions{Inventory: true, Workloads: true, Terminal: true}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); results <- SetAccess(a.dir, selected) }()
	}
	wg.Wait()
	if (<-results == nil) == (<-results == nil) {
		t.Fatal("one review must commit exactly once")
	}
	live := linkReview(t, a, b)
	if live.Review == original.Review || live.Allow != selected.Allow {
		t.Fatal("permissions not committed")
	}
	if err := SuspendRemote(a.dir); err != nil {
		t.Fatal(err)
	}
	if linkReview(t, a, b).Allow != (Permissions{Inventory: true}) || SetAccess(a.dir, live) == nil {
		t.Fatal("suspension lost or stale dialog still valid")
	}
	prior := linkReview(t, a, b)
	if err := Revoke(a.dir, b.id.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if _, err := AccessFor(a.dir, b.id.NodeID); err == nil {
		t.Fatal("revoked permissions still visible")
	}
	enroll(t, b, a, now)
	prior.Allow.Workloads = true
	if linkReview(t, a, b).Allow != (Permissions{}) || SetAccess(a.dir, prior) == nil {
		t.Fatal("permissions crossed reenrollment")
	}
}

func TestLegacyRegistryRequiresReviewAndRejectsDamagedAccess(t *testing.T) {
	for _, version := range []int{1, 2} {
		a, b := newNode(t, 1), newNode(t, 2)
		enroll(t, b, a, time.Now())
		p := filepath.Join(a.dir, RegistryFile)
		reg, err := read(a.dir)
		if err != nil {
			t.Fatal(err)
		}
		save := func() {
			raw, err := json.Marshal(reg)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(p, raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
		reg.Version = version
		delete(reg.Access, b.id.Fingerprint)
		save()
		old, err := AccessFor(a.dir, b.id.NodeID)
		if err != nil || old.Allow != (Permissions{}) || old.Review != "" {
			t.Fatal("legacy link inherited access")
		}
		rows, err := ReviewAccess(a.dir)
		if err != nil || len(rows) != 1 || rows[0] != linkReview(t, a, b) || rows[0].Allow != (Permissions{}) {
			t.Fatal("legacy review failed")
		}
		reg.Version = registryVersion
		save()
		if _, err := AccessFor(a.dir, b.id.NodeID); err == nil {
			t.Fatal("damaged access list admitted")
		}
		damaged := rows[0]
		damaged.Allow.Deploy = true
		reg.Access[b.id.Fingerprint] = damaged
		save()
		if _, err := AccessFor(a.dir, b.id.NodeID); err == nil {
			t.Fatal("invalid permissions admitted")
		}
	}
}

func TestSummaryDoesNotReadOrExposeDetailedInventory(t *testing.T) {
	a, b := newNode(t, 1), newNode(t, 2)
	enroll(t, b, a, time.Now())
	enroll(t, a, b, time.Now())
	marker := "private-test-name"
	a.view.Local = func(context.Context) (Node, bool) {
		return Node{NodeID: a.id.NodeID, PoolName: &marker, Workloads: inventory.Snapshot{Status: "ok", Items: []inventory.Workload{{Kind: "lxc", Name: marker}}}}, true
	}
	a.view.Storage = func() storage.Answer { t.Error("read storage"); return storage.Answer{} }
	a.view.Activity = func(string, uint64) audit.Answer { t.Error("read activity"); return audit.Answer{} }
	a.view.MetricsFrom = func(string, uint64, string, bool, bool) NodeMetrics { t.Error("read metrics"); return NodeMetrics{} }
	listenNode(t, a)
	b.view.dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", a.sock)
	}
	peer := Peer{NodeID: a.id.NodeID, Fingerprint: a.id.Fingerprint, Endpoint: a.endpoint}
	ctx := context.Background()
	check := func(full bool) {
		t.Helper()
		n, err := b.view.fetch(ctx, peer)
		if err != nil {
			t.Fatal(err)
		}
		if full {
			if n.PoolName == nil || len(n.Workloads.Items) != 1 {
				t.Fatal("approved detail missing")
			}
		} else if n.Workloads.Status != "restricted" || n.PoolName != nil || len(n.Workloads.Items) != 0 || n.PoolSpace != nil || n.Status != "ok" {
			t.Fatal("sensitive inventory in summary, or health lost")
		}
	}
	check(false)
	c, base, err := b.view.Client(a.id.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	c.Transport.(*http.Transport).DialContext = b.view.dial
	for _, path := range []string{"metrics", "storage", "activity"} {
		resp, err := c.Get(base[:len(base)-len("control/")] + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 403 {
			t.Errorf("%s returned %d", path, resp.StatusCode)
		}
	}
	row := linkReview(t, a, b)
	row.Allow.Inventory = true
	if err := SetAccess(a.dir, row); err != nil {
		t.Fatal(err)
	}
	check(true)
	row = linkReview(t, a, b)
	row.Allow = Permissions{}
	if err := SetAccess(a.dir, row); err != nil {
		t.Fatal(err)
	}
	check(false)
}
