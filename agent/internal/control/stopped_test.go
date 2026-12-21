package control

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

func stoppedFixture(n testPeer) {
	n.s.lxcState = func(context.Context, string) (string, error) { return "STOPPED", nil }
	n.s.plan.inventory = func(context.Context) inventory.Snapshot {
		return inventory.Snapshot{Status: "ok", Items: []inventory.Workload{{Kind: "lxc", Name: "guest", State: "stopped"}}}
	}
}

func TestStoppedMoveKeepsIntentAcrossRecoveryAndReturn(t *testing.T) {
	a, b, c := againHosts(t)
	owns(t, a, b, c)
	stoppedFixture(a)
	id := sourceWorkload(a.id.NodeID, "guest")
	q := Command{Node: a.id.NodeID, Operation: "plan", Kind: "lxc", Name: "guest", Destination: b.id.NodeID}
	before := b.s.native
	var installs atomic.Int32
	b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		if op == "activate" {
			if !g.KeepStopped {
				return errors.New("unexpected request to start")
			}
			if installs.Add(1) == 1 {
				return errors.New("test interrupted stopped installation")
			}
		}
		return before(r, op, g, out)
	}
	move := confirmReview(t, a, "admin", q)
	_, err := runReviewTask(t, a, "admin", move)
	if err == nil || !strings.Contains(err.Error(), "test interrupted stopped installation") {
		t.Fatalf("interruption: %v", err)
	}
	phase, g, err := a.s.ledger().Observation(id)
	must(t, err)
	if phase != "relinquished" || !g.KeepStopped || a.s.ledger().MayStart(id) {
		t.Fatalf("lost stopped intent: %s %+v", phase, g)
	}
	retry := Command{Operation: "resume-move", Node: a.id.NodeID, Workload: id, Destination: b.id.NodeID, Transaction: g.Transaction}
	_, err = runReviewTask(t, a, "admin", retry)
	must(t, err)
	if installs.Load() != 2 {
		t.Fatal("expected one failed and one successful install")
	}
	onlyOwner(t, id, b, a, b, c)
	owns(t, b, a, c)
	stoppedFixture(b)
	q.Node, q.Destination = b.id.NodeID, a.id.NodeID
	back := confirmReview(t, b, "admin", q)
	_, err = runReviewTask(t, b, "admin", back)
	must(t, err)
	onlyOwner(t, id, a, a, b, c)
	phase, g, err = b.s.ledger().Observation(id)
	must(t, err)
	if phase != "transferred" || !g.KeepStopped || g.Transaction == retry.Transaction {
		t.Fatalf("return: %s %+v", phase, g)
	}
}

func TestStoppedPlanAndBlockedAutostart(t *testing.T) {
	a, _, q := reviewPeers(t)
	stoppedFixture(a)
	older, err := a.s.makePlan(context.Background(), q)
	must(t, err)
	older.proof.stoppedLXC = false
	a.s.reviewSource(context.Background(), &older)
	if older.Ready || !strings.Contains(older.Blocked, "Update the destination") {
		t.Fatal("older receiver cannot install stopped")
	}
	p, err := runReviewTask(t, a, "admin", q)
	must(t, err)
	if !id(p.ReviewID) || p.SourceState != "stopped" || !strings.Contains(p.Stop, "stay stopped") || strings.Contains(strings.Join(p.OnDestination, " "), "it starts") {
		t.Fatalf("stopped plan: %+v", p)
	}
	base, err := a.s.plan.native(context.Background(), "lxc-config", "lxc.lxcpath")
	must(t, err)
	testutil.WriteFile(t, filepath.Join(base, "guest", "config"), reviewLXC+"lxc.start.auto = 1\n")
	p, err = runReviewTask(t, a, "admin", q)
	must(t, err)
	if p.ReviewID != "" || p.Ready || !strings.Contains(p.Blocked, "autostart") {
		t.Fatalf("automatic start accepted: %+v", p)
	}
	a.s.lxcState = func(context.Context, string) (string, error) { return "RUNNING", nil }
	p, err = runReviewTask(t, a, "admin", q)
	must(t, err)
	if p.ReviewID != "" || !strings.Contains(p.Blocked, "MOS and LXC") {
		t.Fatal("disagreement should prevent preparation")
	}
}

func TestStoppedBeforeFenceRechecksAndFailsClosed(t *testing.T) {
	for _, state := range []string{"RUNNING", "FROZEN", ""} {
		t.Run("changed-to-"+state, func(t *testing.T) {
			a, b, c := againHosts(t)
			owns(t, a, b, c)
			stoppedFixture(a)
			must(t, a.s.prepareLXC(context.Background(), Command{Name: "guest", Kind: "lxc", Destination: b.id.NodeID, Memory: 256, Archive: 1024, Expanded: 2048}, func(int, string) error { return nil }))
			id := sourceWorkload(a.id.NodeID, "guest")
			count := 0
			a.s.lxcState = func(context.Context, string) (string, error) {
				count++
				if count == 1 {
					return "STOPPED", nil
				}
				return state, nil
			}
			err := a.s.move(context.Background(), id, b.id.NodeID, uuid.NewString(), func(int, string) error { return nil })
			if err == nil || count != 2 {
				t.Fatalf("state change: %v (%d reads)", err, count)
			}
			onlyOwner(t, id, a, a, b, c)
			if _, err := os.Stat(filepath.Join(a.s.Config.StateDir, "fake-container.json")); err != nil {
				t.Fatal("source changed")
			}
		})
	}
}

func TestStoppedGrantWireAndHelper(t *testing.T) {
	g := migration.Grant{Workload: uuid.NewString(), Transaction: uuid.NewString()}
	key := stageKey(g)
	raw, err := json.Marshal(g)
	must(t, err)
	if strings.Contains(string(raw), "keep_stopped") {
		t.Fatal("changed legacy grant")
	}
	g.KeepStopped = true
	if stageKey(g) == key {
		t.Fatal("stopped and running artifacts have the same identity")
	}
	n, _, ran, workload := invokeFixture(t)
	r, err := n.s.adapter(context.Background(), workload, "")
	must(t, err)
	defer r.dir.Close()
	g.Workload = workload
	must(t, r.run("activate", g, nil))
	if strings.Join(*ran, ",") != "install-stopped" {
		t.Fatalf("unsafe helper choice: %v", *ran)
	}
}
