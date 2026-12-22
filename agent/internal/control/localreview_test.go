package control

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
)

// The first request admits the current administrator. Simulate MOS
// invalidating that login while we inspect the affected resources.
func expireDuringRead(t *testing.T, n testPeer, desk func(desktopRequest) *httptest.ResponseRecorder, q desktopRequest) {
	t.Helper()
	saved := n.s.Federation.Inventory
	defer func() { n.s.Federation.Inventory = saved }()
	calls := 0
	n.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(r *http.Request) (*http.Response, error) {
		calls++
		status := http.StatusOK
		if calls > 1 {
			status = http.StatusForbidden
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}))
	w := desk(q)
	if calls != 2 || w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" || strings.TrimSpace(w.Body.String()) != "refresh the MOS administrator session" {
		t.Fatalf("after revocation got HTTP %d, checks %d", w.Code, calls)
	}
}

func TestLocalReviewLoginExpiresDuringRead(t *testing.T) {
	t.Run("storage", func(t *testing.T) {
		n := newPeer(t, 1)
		f := secondPool(t, n, "containers-a")
		f.host(t, n, true)
		desk, records := adminDesk(t, n)
		check := desktopRequest{Action: "lxc-pool-check"}
		expireDuringRead(t, n, desk, check)
		w := desk(check)
		var v poolView
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Review == nil {
			t.Fatal("missing private review")
		}
		apply := desktopRequest{Action: chooseStorage, Storage: &poolApproval{Name: v.Candidate, Review: v.Review.ID, Confirm: true}}
		expireDuringRead(t, n, desk, apply)
		if desk(apply).Code != 409 {
			t.Fatal("replayed declined pool confirmation")
		}
		if p, err := n.s.localPin("lxc"); err != nil || p != nil || len(recorded(records)) != 0 {
			t.Fatal("unverified storage effect")
		}
	})
	t.Run("host", func(t *testing.T) {
		n := newPeer(t, 1)
		f, q := hostFixture(t, n)
		n.s.host.driver = f
		desk, records := adminDesk(t, n)
		expireDuringRead(t, n, desk, desktopRequest{Action: "host-preview", Host: &q})
		var p hostPlan
		must(t, json.Unmarshal([]byte(hostCall(t, desk, "host-preview", q, 200)), &p))
		q.Confirm, q.Review = true, p.Review.ID
		must(t, json.Unmarshal([]byte(hostCall(t, desk, "host-approve", q, 200)), &p))
		q.Initialize, q.Identity, q.Review = true, p.Identity, p.Review.ID
		expireDuringRead(t, n, desk, desktopRequest{Action: "host-initialize", Host: &q})
		hostCall(t, desk, "host-initialize", q, 409)
		if f.writes != 0 || len(recorded(records)) != 0 {
			t.Fatal("unverified hardware effect")
		}
	})
	t.Run("return", func(t *testing.T) {
		a, b, c, _ := returnHosts(t)
		uid := sourceWorkload(a.id.NodeID, "guest")
		desk, records := adminDesk(t, a)
		q := reviewReturn(t, desk, uid, c.id.NodeID)
		expireDuringRead(t, a, desk, q)
		if desk(q).Code != 409 {
			t.Fatal("replayed declined return")
		}
		if _, ok := a.s.returns.lookup(uid, time.Now()); ok || len(recorded(records)) != 0 {
			t.Fatal("unverified return effect")
		}
		onlyOwner(t, uid, c, a, b, c)
	})
	t.Run("removal", func(t *testing.T) {
		a, b, c := threePaired(t)
		waitFor(t, func() bool { _, err := a.s.Jobs.Busy(); return err == nil })
		routeAll(a, b, c)
		desk, records := adminDesk(t, a)
		q := reviewedRemoval(t, desk, b, false)
		expireDuringRead(t, a, desk, q)
		if desk(q).Code != 409 || len(recorded(records)) != 0 {
			t.Fatal("replayed declined removal")
		}
		reviewedRemoval(t, desk, b, false)
	})
}

func TestLocalReviewDoesNotStoreSession(t *testing.T) {
	var book adminReviews
	now := time.Now()
	if _, err := book.issue("admin", "", "pool", "a", now); err == nil {
		t.Fatal("empty login")
	}
	if _, err := book.issue("admin", "fixture", "pool", "", now); err == nil {
		t.Fatal("missing facts")
	}
	v, err := book.issue("admin", "private-marker", "pool", "a", now)
	must(t, err)
	ref := book.pending[v.ID]
	if ref.proof == definitionHash([]byte("private-marker")) || strings.Contains(ref.proof, "private-marker") || ref.actor != "admin" || ref.action != "pool" {
		t.Fatal("retained a session identifier")
	}
	if book.take("admin", "different", "pool", v.ID, "a", now) == nil || book.take("admin", "private-marker", "pool", v.ID, "a", now) == nil {
		t.Fatal("cross-login confirmation did not consume the review")
	}
}
