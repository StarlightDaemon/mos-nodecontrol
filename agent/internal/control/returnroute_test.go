package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/google/uuid"
)

func returnHosts(t *testing.T) (testPeer, testPeer, testPeer, Command) {
	t.Helper()
	a, b, c := againHosts(t)
	advancedMove(t, a, b, 256, 1024, 2048)
	owns(t, b, a, c)
	_, err := automatic(t, b, c, 80, 264, 264)
	must(t, err)
	owns(t, c, a, b)
	uid := sourceWorkload(a.id.NodeID, "guest")
	onlyOwner(t, uid, c, a, b, c)
	return a, b, c, Command{Kind: "lxc", Operation: "plan", Name: "guest", Node: c.id.NodeID, Destination: a.id.NodeID, RequestedBy: "admin"}
}

type returnDesk func(desktopRequest) *httptest.ResponseRecorder

func reviewReturn(t *testing.T, desk returnDesk, uid, owner string) desktopRequest {
	t.Helper()
	request := desktopRequest{Action: "return-check", Return: &returnRequest{Workload: uid, Owner: owner}}
	w := desk(request)
	var view returnView
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil || view.Review == nil || !id(view.Review.ID) ||
		view.Workload != uid || view.Owner != owner || view.Epoch != 3 || view.Fingerprint == "" || !id(view.Via) {
		t.Fatalf("direct return check %d: %s", w.Code, w.Body.String())
	}
	for _, private := range []string{"receipt", "binding", "/config", "template", "sha256", "peers"} {
		if strings.Contains(w.Body.String(), private) {
			t.Fatal("private transfer data exposed", private)
		}
	}
	request.Action = approveReturn
	request.Return.Confirm = true
	request.Return.Review = view.Review.ID
	return request
}

func authorizeReturn(t *testing.T, desk returnDesk, uid, owner string) string {
	t.Helper()
	apply := reviewReturn(t, desk, uid, owner)
	var view returnView
	w := desk(apply)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil || view.Review != nil || view.Pending == nil || !id(view.Pending.ID) {
		t.Fatal("direct return approval", w.Code, w.Body.String())
	}
	if desk(apply).Code != 409 {
		t.Fatal("reused approval")
	}
	return view.Pending.ID
}

func TestReturnRouteSignedRoundTrip(t *testing.T) {
	a, b, c, q := returnHosts(t)
	uid := sourceWorkload(a.id.NodeID, "guest")
	desk, audits := adminDesk(t, a)
	if w := callDesk(t, a.s, encryptRequest(t, a.s, desktopRequest{Action: "return-check", Return: &returnRequest{Workload: uid, Owner: c.id.NodeID}})); w.Code != 403 {
		t.Fatal("unauthenticated request")
	}
	authorizeReturn(t, desk, uid, c.id.NodeID)
	onlyOwner(t, uid, c, a, b, c)
	if len(savedGuest(t, a).Peers) != 1 {
		t.Fatal("approval changed the profile before preparation")
	}
	move := confirmReview(t, c, "admin", q)
	_, err := runReviewTask(t, c, "admin", move)
	must(t, err)
	onlyOwner(t, uid, a, a, b, c)
	if !slices.Contains(savedGuest(t, a).Peers, c.id.NodeID) {
		t.Fatal("prepared source missing from saved profile")
	}
	if _, ok := a.s.returns.lookup(uid, time.Now()); ok {
		t.Fatal("permit survived use")
	}
	if !strings.Contains(strings.Join(recorded(audits), " "), "direct return prepared") {
		t.Fatal("approval not recorded")
	}
	owns(t, a, b, c)
	_, err = automatic(t, a, c, 256, 1024, 2048)
	must(t, err)
	onlyOwner(t, uid, c, a, b, c)
}

func TestReturnRouteCancelsAndExpires(t *testing.T) {
	a, b, c, q := returnHosts(t)
	uid := sourceWorkload(a.id.NodeID, "guest")
	desk, _ := adminDesk(t, a)
	apply := reviewReturn(t, desk, uid, c.id.NodeID)
	apply.Return.Confirm = false
	if desk(apply).Code != 409 {
		t.Fatal("unconfirmed")
	}
	revision := authorizeReturn(t, desk, uid, c.id.NodeID)
	move := confirmReview(t, c, "admin", q)
	cancel := desktopRequest{Action: "return-cancel", Return: &returnRequest{Workload: uid, Owner: c.id.NodeID, Review: uuid.NewString(), Confirm: true}}
	if desk(cancel).Code != 409 {
		t.Fatal("different revision cancelled")
	}
	cancel.Return.Review = revision
	if desk(cancel).Code != 200 || desk(cancel).Code != 409 {
		t.Fatal("cancellation")
	}
	authorizeReturn(t, desk, uid, c.id.NodeID)
	if _, err := runReviewTask(t, c, "admin", move); !errors.Is(err, errPlanChanged) {
		t.Fatal("renewed approval retained stale plan", err)
	}
	if _, ok := a.s.returns.lookup(uid, time.Now().Add(reviewLifetime)); ok {
		t.Fatal("expired approval")
	}
	p, err := c.s.makePlan(context.Background(), q)
	must(t, err)
	if p.Ready || !checkFailed(p, "The destination accepts this workload from this server") {
		t.Fatal("expired approval still allowed planning")
	}
	onlyOwner(t, uid, c, a, b, c)
}

func TestReturnRouteRejectsChangedTrust(t *testing.T) {
	a, b, c, _ := returnHosts(t)
	uid := sourceWorkload(a.id.NodeID, "guest")
	desk, _ := adminDesk(t, a)
	request := reviewReturn(t, desk, uid, c.id.NodeID)
	must(t, federation.SuspendRemote(b.s.Config.StateDir))
	if desk(request).Code != 409 {
		t.Fatal("previous destination permission ignored")
	}
	if _, ok := a.s.returns.lookup(uid, time.Now()); ok {
		t.Fatal("permission saved")
	}
	onlyOwner(t, uid, c, a, b, c)
}

func TestReturnRouteComposeWithVolume(t *testing.T) {
	a, b, c := composeHosts(t)
	operatorProject(t, a, "")
	uid := composeID(a.id.NodeID, "app")
	_, err := automaticCompose(t, a, b, "")
	must(t, err)
	composeOwner(t, uid, b, a, b, c)
	_, err = automaticCompose(t, b, c, "")
	must(t, err)
	epoch := composeOwner(t, uid, c, a, b, c)
	if p, err := automaticCompose(t, c, a, ""); err == nil || p.Ready {
		t.Fatal("unapproved return")
	}
	original := a.s.Federation.Inventory
	desk, _ := adminDesk(t, a.testPeer)
	authorizeReturn(t, desk, uid, c.id.NodeID)
	a.s.Federation.Inventory = original
	composeOwner(t, uid, c, a, b, c)
	must(t, os.WriteFile(filepath.Join(c.volume("db"), "data.txt"), []byte("changed on third host"), 0600))
	_, err = automaticCompose(t, c, a, "")
	must(t, err)
	if composeOwner(t, uid, a, a, b, c) <= epoch || readTree(a.volume("db"))["data.txt"] != "changed on third host" {
		t.Fatal("direct return lost data or did not advance ownership")
	}
}

func TestReturnRouteRechecksBothWitnessesBeforePreparation(t *testing.T) {
	a, b, c, _ := returnHosts(t)
	uid := sourceWorkload(a.id.NodeID, "guest")
	desk, _ := adminDesk(t, a)
	authorizeReturn(t, desk, uid, c.id.NodeID)
	check := func() error {
		a.s.runtimeMu.Lock()
		defer a.s.runtimeMu.Unlock()
		_, err := a.s.incomingRoute(context.Background(), uid, "guest", "lxc", c.id.NodeID)
		return err
	}
	must(t, check())
	// The grant names C but C sends the workload back to B first.
	_, err := automatic(t, c, b, 256, 1024, 2048)
	must(t, err)
	if err = check(); !errors.Is(err, errReturnProof) {
		t.Fatal("previous grant reused after ownership changed", err)
	}
	onlyOwner(t, uid, b, a, b, c)
	if len(savedGuest(t, a).Peers) != 1 {
		t.Fatal("stale permission changed saved peer list")
	}
}

func TestReturnProofRequiresExactPriorReceipt(t *testing.T) {
	a, b, c, _ := returnHosts(t)
	uid := sourceWorkload(a.id.NodeID, "guest")
	q := returnQuestion{Workload: uid, Via: b.id.NodeID, Owner: c.id.NodeID, Kind: "lxc", Epoch: 3}
	send := func(host testPeer, q returnQuestion) (returnEvidence, error) {
		var reply returnEvidence
		err := a.s.rpc(context.Background(), host.id.NodeID, "return-proof", q, &reply)
		return reply, err
	}
	assertRefused := func(host testPeer, q returnQuestion) {
		t.Helper()
		if reply, err := send(host, q); err == nil || reply != (returnEvidence{}) {
			t.Fatal("unverified information disclosed")
		}
	}
	assertRefused(c, q)
	prior, err := send(b, q)
	must(t, err)
	q.Receipt = prior.Receipt
	assertRefused(b, q)
	owned, err := send(c, q)
	must(t, err)
	if !validProof(owned.Receipt) || owned.Receipt != prior.Receipt {
		t.Fatal("different handoff")
	}
	for _, edit := range []func(*returnQuestion){
		func(q *returnQuestion) { q.Kind = "compose" },
		func(q *returnQuestion) { q.Epoch++ },
		func(q *returnQuestion) { q.Workload = uuid.NewString() },
		func(q *returnQuestion) { q.Via = a.id.NodeID },
		func(q *returnQuestion) { q.Owner = b.id.NodeID },
		func(q *returnQuestion) { q.Receipt = strings.Repeat("1", 64) },
	} {
		changed := q
		edit(&changed)
		assertRefused(c, changed)
	}
	onlyOwner(t, uid, c, a, b, c)
}

func TestReturnRouteCannotMoveToNewLogin(t *testing.T) {
	a, b, c, _ := returnHosts(t)
	uid := sourceWorkload(a.id.NodeID, "guest")
	first, _ := adminDesk(t, a)
	apply := reviewReturn(t, first, uid, c.id.NodeID)
	second, records := adminDesk(t, a)
	if w := second(apply); w.Code != 409 {
		t.Fatalf("new login reused the old return review, HTTP %d", w.Code)
	}
	if _, ok := a.s.returns.lookup(uid, time.Now()); ok || len(recorded(records)) != 0 {
		t.Fatal("unreviewed return")
	}
	onlyOwner(t, uid, c, a, b, c)
	authorizeReturn(t, second, uid, c.id.NodeID)
}
