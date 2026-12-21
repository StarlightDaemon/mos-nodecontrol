package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/google/uuid"
)

func requestAccess(t *testing.T, a, b testPeer, path string, v any) (int, string) {
	t.Helper()
	raw, err := json.Marshal(v)
	must(t, err)
	return deliverMethod(a, "POST", b.id.NodeID, path, raw, signAs(t, b, a, "POST", path, raw))
}

func TestLinkAccessLocalAdminAndSignedCommands(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	linkSummary(t, a, b)
	pair(t, b, a)
	desk, log := adminDesk(t, a)
	row, err := federation.AccessFor(a.s.Config.StateDir, b.id.NodeID)
	must(t, err)
	if row.Allow != (federation.Permissions{}) {
		t.Fatal("pairing gave extra rights")
	}
	if w := desk(desktopRequest{Action: "access-list"}); w.Code != 200 || !strings.Contains(w.Body.String(), row.Review) {
		t.Fatal("access review unavailable")
	}
	status := Command{Node: a.id.NodeID, Operation: "status"}
	if code, msg := requestAccess(t, a, b, "command", status); code != 409 || !strings.Contains(msg, "inventory permission") || strings.Contains(msg, "profiles") {
		t.Fatalf("status without access: %d %s", code, msg)
	}
	row.Allow.Inventory = true
	if w := callDesk(t, a.s, encryptRequest(t, a.s, desktopRequest{Action: "access-set", Access: &row})); w.Code != 403 {
		t.Fatalf("administrator check skipped: %d", w.Code)
	}
	if w := desk(desktopRequest{Action: "access-set", Access: &row}); w.Code != 200 {
		t.Fatalf("access grant refused: %s", w.Body.String())
	}
	if w := desk(desktopRequest{Action: "access-set", Access: &row}); w.Code == 200 {
		t.Fatal("reused stale approval")
	}
	if code, msg := requestAccess(t, a, b, "command", status); code != 200 || !strings.Contains(msg, "profiles") || !strings.Contains(msg, `"unlocked":false`) || !strings.Contains(msg, `"workload_access":false`) {
		t.Fatalf("authorized read: %d %s", code, msg)
	}
	q := Command{Node: a.id.NodeID, Operation: "maintenance-on", Key: uuid.NewString()}
	if code, msg := requestAccess(t, a, b, "command", q); code != 409 || !strings.Contains(msg, "workload control permission") {
		t.Fatalf("observer changed maintenance: %d %s", code, msg)
	}
	if on, err := a.s.maintenance(); err != nil || on {
		t.Fatal("denied command changed state")
	}
	for _, path := range []string{"plan-facts", "placement", "compose-placement", "preflight", "plan-placement", "commit", "prepare", "placement-proof", "verify-activation", "maintenance", "maintenance-ticket", "deploy", "terminal", "access-set"} {
		if code, msg := requestAccess(t, a, b, path, row); code != 409 || !strings.Contains(msg, "permission required") {
			t.Fatalf("%s not gated: %d %s", path, code, msg)
		}
	}
	if w := desk(desktopRequest{Action: "access-suspend"}); w.Code != 200 {
		t.Fatal("failed to suspend controls")
	}
	if !strings.Contains(strings.Join(*log, " "), audit.PeerAccess) || strings.Contains(strings.Join(*log, " "), row.Review) {
		t.Fatal("missing audit or access review exposed in log")
	}
}

func TestLinkAccessWorkloadsAreSeparateFromOtherHostActions(t *testing.T) {
	a, b := twoPaired(t)
	allowLink(t, a, b, federation.Permissions{Inventory: true, Workloads: true})
	for _, path := range []string{"deploy", "terminal", "maintenance-ticket", "maintenance"} {
		if _, err := a.s.requireAccess(b.id.NodeID, path); err == nil {
			t.Fatalf("workload permission included %s", path)
		}
	}
	raw, err := json.Marshal(Command{Node: a.id.NodeID, Operation: "maintenance-on", Key: uuid.NewString()})
	must(t, err)
	if code, _, _ := deliver(a, b.id.NodeID, "command", raw, ""); code != http.StatusForbidden {
		t.Fatal("unsigned command accepted")
	}
	if _, err = a.s.requireAccess(b.id.NodeID, "prepare"); err != nil {
		t.Fatal(err)
	}
	if err = federation.SuspendRemote(a.s.Config.StateDir); err != nil {
		t.Fatal(err)
	}
	if _, err = a.s.requireAccess(b.id.NodeID, "prepare"); err == nil {
		t.Fatal("suspension let a peer prepare")
	}
	if _, err = b.s.requireAccess(a.id.NodeID, "prepare"); err != nil {
		t.Fatal("changed permission on another server")
	}
}

func TestQueuedCommandCannotSurvivePermissionChange(t *testing.T) {
	a, b := twoPaired(t)
	q := Command{Node: a.id.NodeID, Operation: "maintenance-on", Key: uuid.NewString()}
	raw, err := json.Marshal(taskFor(t, a, b.id.NodeID, q))
	must(t, err)
	// A peer cannot send this root-only field even if it knows the value.
	if code, _ := deliverMethod(a, "POST", b.id.NodeID, "command", raw, signAs(t, b, a, "POST", "command", raw)); code == 200 {
		t.Fatal("peer supplied queue metadata")
	}
	allowLink(t, a, b, federation.Permissions{Inventory: true})
	allowLink(t, a, b, federation.Permissions{Inventory: true, Workloads: true})
	task := tasks.Task{ID: uuid.NewString(), Actor: b.id.NodeID}
	err = a.s.Execute(context.Background(), task, string(raw), func(int, string) error { return nil })
	if !errors.Is(err, errLinkChanged) {
		t.Fatalf("executed across permission change: %v", err)
	}
	if on, err := a.s.maintenance(); err != nil || on {
		t.Fatal("stale command changed state")
	}
}

func TestLinkAccessRegrantRequiresFreshMovePlan(t *testing.T) {
	a, b, q := reviewPeers(t)
	c := newPeer(t, 3)
	link(t, a, c)
	routeAll(a, b, c)
	move := confirmReview(t, a, c.id.NodeID, q)
	allowLink(t, a, c, federation.Permissions{Inventory: true})
	allowLink(t, a, c, federation.Permissions{Inventory: true, Workloads: true})
	if _, err := runReviewTask(t, a, c.id.NodeID, move); !errors.Is(err, errPlanChanged) {
		t.Fatalf("confirmed across a permission change: %v", err)
	}
}
