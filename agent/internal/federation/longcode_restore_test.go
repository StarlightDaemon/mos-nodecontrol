package federation

import (
	"testing"
	"time"
)

// restartLong restarts a node with "longPairingCode": true, as an
// administrator does after changing the setting.
func (n *lanNode) restartLong() {
	n.stop()
	n.build()
	n.long()
	n.start()
}

// A 6-digit request saved before the approving server turned the long code
// on is not offered for approval after the restart, and cannot be approved.
func TestLongCodeDropsSavedShortRequestOnApprover(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	out := a.request(b)
	in := b.waiting()
	if len(in) != 1 || in[0].CodeDigits != shortCode || out.CodeDigits != shortCode {
		t.Fatalf("setup: %+v %+v", in, out)
	}
	b.restartLong()
	if again := b.waiting(); len(again) != 0 {
		t.Errorf("a 6-digit request is offered for approval with the long code on: %+v", again)
	}
	if err := b.view.Pair.Approve(in[0].ID); err == nil {
		t.Error("a 6-digit request was approved with the long code on")
	}
	time.Sleep(100 * time.Millisecond) // a few polls of the requester
	if _, ok := b.peers()[a.id.Fingerprint]; ok || linked(a, b) {
		t.Fatal("paired with a 6-digit code after the long code was turned on")
	}
}

// A 6-digit request this server sent before it turned the long code on is
// withdrawn after the restart, also on the other server, and is never
// completed.
func TestLongCodeWithdrawsSavedShortRequestOnRequester(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	out := a.request(b)
	in := b.waiting()
	if len(in) != 1 || out.CodeDigits != shortCode {
		t.Fatalf("setup: %+v %+v", in, out)
	}
	a.restartLong()
	eventually(t, "the requester to settle its saved request", func() bool { return len(a.outgoing()) == 0 })
	approveErr := b.view.Pair.Approve(in[0].ID)
	time.Sleep(100 * time.Millisecond)
	if _, ok := a.peers()[b.id.Fingerprint]; ok {
		t.Fatal("the requester completed a 6-digit pairing after the long code was turned on")
	}
	if approveErr == nil {
		t.Error("the withdrawn request could still be approved on the other server")
	}
	if !a.said("asks for 10 digits") {
		t.Error("the requester's administrator was not told why the request ended")
	}
}
