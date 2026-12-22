package control

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

func removalPreview(t *testing.T, desk func(desktopRequest) *httptest.ResponseRecorder, target testPeer, tell bool) (desktopRequest, removalView) {
	t.Helper()
	q := desktopRequest{Action: "removal-review", Pin: target.id.Fingerprint, ID: target.id.NodeID, Tell: tell}
	r := desk(q)
	var v removalView
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &v) != nil || v.Node != q.ID || v.Pin != q.Pin || v.Review == nil || !id(v.Review.ID) {
		t.Fatalf("review failed %d %s", r.Code, r.Body)
	}
	q.Action, q.RemovalReview = "remove", v.Review.ID
	return q, v
}

// Keep an authenticated transport open through local revocation. The
// running server must recheck every request on this exact connection.
func TestRemovalCutsOffExistingConnection(t *testing.T) {
	a, b := twoPaired(t)
	allowLink(t, a, b, federation.Permissions{})
	waitFor(t, func() bool { _, e := a.s.Jobs.Busy(); return e == nil })
	desk, _ := adminDesk(t, a)
	client, base, err := b.s.client(a.id.NodeID)
	must(t, err)
	client.Transport.(*http.Transport).DisableKeepAlives = false
	defer client.CloseIdleConnections()
	get := func(want int, reuse bool) {
		t.Helper()
		var used atomic.Bool
		ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { used.Store(info.Reused) }})
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(base, "control/")+"node", nil)
		must(t, err)
		resp, err := client.Do(req)
		must(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		must(t, err)
		if resp.StatusCode != want || used.Load() != reuse || (want == http.StatusForbidden && strings.Contains(string(body), a.id.NodeID)) {
			t.Fatalf("reused %v status %d", used.Load(), resp.StatusCode)
		}
	}
	get(200, false)
	get(200, true)
	routeAll(a) // no reciprocal confirmation, so the caller still wants to read
	if r := desk(reviewedRemoval(t, desk, b, false)); r.Code != 200 {
		t.Fatal("local removal failed")
	}
	get(http.StatusForbidden, true)
}

func reviewedRemoval(t *testing.T, desk func(desktopRequest) *httptest.ResponseRecorder, target testPeer, tell bool) desktopRequest {
	t.Helper()
	q, _ := removalPreview(t, desk, target, tell)
	return q
}

func disconnectBody(t *testing.T, sender, recipient testPeer) []byte {
	t.Helper()
	req := []byte("{}")
	code, answer := deliverMethod(recipient, "POST", sender.id.NodeID, "disconnect-check", req, signAs(t, sender, recipient, "POST", "disconnect-check", req))
	var ticket disconnectConfirmation
	if code != 200 || json.Unmarshal([]byte(answer), &ticket) != nil || !id(ticket.ID) {
		t.Fatal("disconnect review missing", code)
	}
	body, err := json.Marshal(ticket)
	must(t, err)
	return body
}

func TestRemovalReviewProtectsNewLinkAndScope(t *testing.T) {
	a, b, c := threePaired(t)
	waitFor(t, func() bool { _, err := a.s.Jobs.Busy(); return err == nil })
	desk, record := adminDesk(t, a)
	routeAll(a, b, c)
	unsigned := desktopRequest{Action: "removal-review", Pin: b.id.Fingerprint, ID: b.id.NodeID}
	if r := callDesk(t, a.s, encryptRequest(t, a.s, unsigned)); r.Code != 403 || strings.Contains(r.Body.String(), "profiles") {
		t.Fatal("unauthenticated review returned facts")
	}
	if r := desk(desktopRequest{Action: "remove", Pin: b.id.Fingerprint}); r.Code != 409 {
		t.Fatal("unreviewed removal")
	}
	q := reviewedRemoval(t, desk, b, false)
	q.Tell = true
	if r := desk(q); r.Code != 409 {
		t.Fatal("reviewed target list changed")
	}
	q.Tell = false
	if r := desk(q); r.Code != 409 {
		t.Fatal("old ticket was not consumed")
	}
	q, v := removalPreview(t, desk, b, true)
	if len(v.Notify) != 1 || v.Notify[0] != c.id.NodeID {
		t.Fatal("wrong recipients")
	}
	allowLink(t, a, c, federation.Permissions{})
	if r := desk(q); r.Code != 409 {
		t.Fatal("changed notification recipient")
	}
	q = reviewedRemoval(t, desk, b, false)
	old, err := federation.AccessFor(a.s.Config.StateDir, b.id.NodeID)
	must(t, err)
	must(t, federation.Revoke(a.s.Config.StateDir, b.id.Fingerprint))
	pair(t, a, b)
	if r := desk(q); r.Code != 409 || federation.RevokeReviewed(a.s.Config.StateDir, old) == nil {
		t.Fatal("review survived re-pair")
	}
	for _, p := range []struct{ local, other testPeer }{{a, b}, {b, a}, {a, c}} {
		if _, err := federation.AccessFor(p.local.s.Config.StateDir, p.other.id.NodeID); err != nil {
			t.Fatal("changed before valid confirmation", err)
		}
	}
	if strings.Contains(strings.Join(recorded(record), " "), q.RemovalReview) {
		t.Fatal("review ID in activity")
	}
}

func TestRemovalReviewShowsFencedMoveAndUnavailableTasks(t *testing.T) {
	a, b := twoPaired(t)
	desk, _ := adminDesk(t, a)
	work := uuid.NewString()
	fixture(t, a, b, work)
	must(t, os.Remove(a.s.Config.MountInfoPath))
	must(t, os.Mkdir(a.s.ledger().Dir, 0700))
	must(t, a.s.ledger().Adopt(work))
	q, v := removalPreview(t, desk, b, false)
	if !v.TasksIncomplete || v.ProfilesIncomplete || len(v.Profiles) != 1 || v.Profiles[0].Phase != "owner" || v.Profiles[0].Name != "guest" || v.Profiles[0].ID != work {
		t.Fatalf("impact %+v", v)
	}
	g := migration.Grant{Transaction: uuid.NewString(), Workload: work, Source: a.id.NodeID, Destination: b.id.NodeID, Epoch: 2, Digest: strings.Repeat("1", 64)}
	must(t, a.s.ledger().Fence(g, noRuntime{}))
	if r := desk(q); r.Code != 409 {
		t.Fatal("moved during confirmation")
	}
	q, v = removalPreview(t, desk, b, false)
	raw, err := json.Marshal(v)
	must(t, err)
	if len(v.Profiles) != 1 || !v.Profiles[0].Unfinished || v.Profiles[0].Phase != "fenced" {
		t.Fatal("lost unfinished move")
	}
	for _, private := range []string{g.Transaction, g.Digest, "/guest", "rootfs", "guestnet", "template", a.s.Config.StateDir} {
		if strings.Contains(string(raw), private) {
			t.Fatal("private detail in removal review")
		}
	}
	if r := desk(q); r.Code != 200 || !strings.Contains(r.Body.String(), `"local":true`) {
		t.Fatalf("removal unavailable %d %s", r.Code, r.Body)
	}
	phase, after, err := a.s.ledger().Observation(work)
	must(t, err)
	if phase != "fenced" || after.Transaction != g.Transaction || a.s.ledger().MayStart(work) {
		t.Fatal("removal changed execution authority")
	}
}

func TestRemovalUnavailableProfilesAndOfflinePeers(t *testing.T) {
	a, b, c := threePaired(t)
	desk, _ := adminDesk(t, a)
	routeAll(a)
	must(t, os.Remove(a.s.Config.MountInfoPath))
	must(t, os.WriteFile(filepath.Join(a.s.Config.StateDir, "profiles.json"), []byte("{"), 0600))
	q, v := removalPreview(t, desk, b, true)
	if !v.ProfilesIncomplete || !v.TasksIncomplete {
		t.Fatal("missing information presented as complete")
	}
	r := desk(q)
	var out struct {
		Local, Remote bool
		Pending       []string
	}
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &out) != nil || !out.Local || out.Remote || len(out.Pending) != 1 || out.Pending[0] != c.id.NodeID {
		t.Fatalf("pending result %d %s", r.Code, r.Body)
	}
	if _, err := federation.AccessFor(b.s.Config.StateDir, a.id.NodeID); err != nil {
		t.Fatal("offline link changed")
	}
}

func TestDisconnectNeedsFreshSignedApproval(t *testing.T) {
	a, b, c := threePaired(t)
	send := func(from testPeer, body []byte) int {
		code, _ := deliverMethod(a, "POST", from.id.NodeID, "disconnect", body, signAs(t, from, a, "POST", "disconnect", body))
		return code
	}
	if send(b, []byte("{}")) == http.StatusOK {
		t.Fatal("legacy signed disconnect without link approval")
	}
	old := disconnectBody(t, b, a)
	if send(c, old) == 200 {
		t.Fatal("used someone else's approval")
	}
	allowLink(t, a, b, federation.Permissions{})
	if send(b, old) == 200 {
		t.Fatal("changed grant accepted")
	}
	next := disconnectBody(t, b, a)
	sig := signAs(t, b, a, "POST", "disconnect", next)
	if code, _ := deliverMethod(a, "POST", b.id.NodeID, "disconnect", next, sig); code != 200 {
		t.Fatal("current approval refused", code)
	}
	pair(t, a, b)
	if code, _ := deliverMethod(a, "POST", b.id.NodeID, "disconnect", next, sig); code == 200 {
		t.Fatal("replayed disconnect removed new link")
	}
	if _, err := federation.AccessFor(a.s.Config.StateDir, b.id.NodeID); err != nil {
		t.Fatal(err)
	}
}

func TestRemovalCannotMoveToNewLogin(t *testing.T) {
	a, b, c := threePaired(t)
	waitFor(t, func() bool { _, err := a.s.Jobs.Busy(); return err == nil })
	routeAll(a, b, c)
	first, _ := adminDesk(t, a)
	apply := reviewedRemoval(t, first, b, false)
	second, records := adminDesk(t, a)
	if w := second(apply); w.Code != 409 {
		t.Fatalf("new login reused the old removal review, HTTP %d", w.Code)
	}
	if len(recorded(records)) != 0 {
		t.Fatal("unreviewed removal")
	}
	reviewedRemoval(t, second, b, false)
}
