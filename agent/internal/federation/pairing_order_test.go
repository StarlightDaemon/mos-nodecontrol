package federation

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// Run individual polls synchronously so the order is independent of the
// scheduler. The other end still handles real pairing messages over fakeLAN.
func pairingStep(t *testing.T) (*lanNode, *lanNode, *outbound) {
	t.Helper()
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5), newLANNode(t, l, "nas-b", 6).start()
	p := a.view.Pair
	p.polling = true
	a.start()
	a.request(b)
	if len(p.out) != 1 {
		t.Fatal("missing outgoing request")
	}
	return a, b, p.out[0]
}

func TestPairExpiryReportedByEitherSide(t *testing.T) {
	for _, side := range []string{"requester", "receiver"} {
		t.Run(side, func(t *testing.T) {
			a, b, rec := pairingStep(t)
			advanced := a
			if side == "receiver" {
				advanced = b
			}
			advanced.offset.Store(int64(pairLifetime + time.Second))
			p := a.view.Pair
			p.poll(bg, rec)
			_, out, events := p.View()
			if len(out) != 0 || len(events) == 0 || events[len(events)-1].Kind != "expired" || !a.said("The pairing request to nas-b expired") {
				t.Fatalf("expiry on %s left %d requests and events %+v", side, len(out), events)
			}
			if len(a.peers())+len(b.peers()) != 0 {
				t.Fatal("expiry enrolled a peer")
			}
		})
	}
}

// Hold a genuine approval in transit. It can only commit the request
// that was still waiting when the approval arrived.
func TestPairApprovalOrdering(t *testing.T) {
	for _, action := range []string{"waiting", "cancel", "replace", "expire", "reopen", "complete twice"} {
		t.Run(action, func(t *testing.T) {
			a, b, rec := pairingStep(t)
			p := a.view.Pair
			if err := b.view.Pair.Approve(rec.ID); err != nil {
				t.Fatal(err)
			}
			client, err := p.pairClient(rec.Fingerprint)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(bg, 5*time.Second)
			defer cancel()
			status, raw, cs, err := exchange(ctx, client, http.MethodGet, "https://"+rec.Endpoint+"/v1/pair/status/"+rec.ID, nil)
			var reply struct{ Approved json.RawMessage }
			if err != nil || status != http.StatusOK || json.Unmarshal(raw, &reply) != nil || len(reply.Approved) == 0 {
				t.Fatalf("collecting approval returned %d, %v", status, err)
			}
			want := 0
			switch action {
			case "waiting":
				want = 1
			case "cancel":
				if err := p.Cancel(bg, rec.ID); err != nil {
					t.Fatal(err)
				}
			case "replace":
				if err := Revoke(b.dir, a.id.Fingerprint); err != nil || len(b.waiting()) != 0 {
					t.Fatal("could not remove one-sided link", err)
				}
				next := a.request(b)
				p.complete(bg, rec, reply.Approved, cs)
				if out := a.outgoing(); len(a.peers()) != 0 || len(out) != 1 || out[0].ID != next.ID || next.ID == rec.ID {
					t.Fatal("old approval affected the replacement request")
				}
				return
			case "expire":
				a.offset.Store(int64(pairLifetime + time.Second))
			case "reopen":
				for _, lock := range []bool{true, false} {
					if err := SetPairingLock(a.dir, lock); err != nil {
						t.Fatal(err)
					}
				}
			case "complete twice":
				p.complete(bg, rec, reply.Approved, cs)
				if len(a.peers()) != 1 {
					t.Fatal("initial approval failed")
				}
				if err := Revoke(a.dir, rec.Fingerprint); err != nil {
					t.Fatal(err)
				}
			}
			p.complete(bg, rec, reply.Approved, cs)
			if len(a.peers()) != want || len(a.outgoing()) != 0 || len(b.peers()) != 1 {
				t.Fatalf("%s left %d local links, %d requests and %d remote links", action, len(a.peers()), len(a.outgoing()), len(b.peers()))
			}
			if action == "cancel" {
				a.restart()
				if len(a.outgoing()) != 0 || len(a.peers()) != 0 {
					t.Fatal("cancellation did not survive restart")
				}
			}
		})
	}
}

func TestPairingViewDropsOldComparison(t *testing.T) {
	for _, event := range []string{"approved", "expired", "window replaced", "storage lost"} {
		t.Run(event, func(t *testing.T) {
			a, b, rec := pairingStep(t)
			requests := b.waiting()
			if len(requests) != 1 || requests[0].Code == "" {
				t.Fatal("missing pending comparison")
			}
			switch event {
			case "approved":
				if err := b.view.Pair.Approve(rec.ID); err != nil {
					t.Fatal(err)
				}
				requests = b.waiting()
				if len(requests) != 1 || requests[0].State != "approved" || requests[0].Code != "" {
					t.Fatal("finished comparison retained on the approving host")
				}
				a.view.Pair.poll(bg, rec)
				if !linked(a, b) {
					t.Fatal("comparison cleanup prevented completion")
				}
				return
			case "expired":
				a.offset.Store(int64(pairLifetime + time.Second))
			case "window replaced":
				if err := writePairingLock(a.dir, false, time.Now().Add(-time.Minute)); err != nil {
					t.Fatal(err)
				}
			case "storage lost":
				a.view.Pair.failed.Store(true)
			}
			state := a.view.State("0.9.9")
			if len(state.Outgoing) != 0 || event == "storage lost" && !state.PairingLocked {
				t.Fatal("inactive comparison visible before the next poll")
			}
			if len(a.peers())+len(b.peers()) != 0 {
				t.Fatal("reading the page enrolled a server")
			}
		})
	}
}
