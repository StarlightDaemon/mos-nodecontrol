package control

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A server whose workload controls are locked answers a move request with
// one of two fixed texts. The sender names that server and says what to do
// there; any other refusal is passed on as it is (OL-082 note 1).
func TestALockedServerIsNamedWithWhatToDo(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	link(t, a, b)
	for _, body := range []string{"local write authority locked", "write access locked"} {
		for _, path := range []string{"commit", "target-check", "plan-facts"} {
			olderServer(a, 409, body)
			var out map[string]any
			err := a.s.rpc(context.Background(), b.id.NodeID, path, struct{}{}, &out)
			if err == nil || !errors.As(err, new(peerLocked)) {
				t.Fatalf("%s %q: %v", path, body, err)
			}
			for _, want := range []string{"peer refused: workload controls are locked on " + b.id.NodeID, "open the MOS NodeControl page of that server", "Enable workload controls"} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("%s %q lacks %q: %v", path, body, want, err)
				}
			}
			if strings.Contains(err.Error(), body) {
				t.Fatalf("%s: the fixed text is repeated: %v", path, err)
			}
			if got := askFailure(err); got != "workload controls are locked on that server" {
				t.Fatalf("%s: plan words: %q", path, got)
			}
		}
	}
	olderServer(a, 409, "something else")
	var out map[string]any
	err := a.s.rpc(context.Background(), b.id.NodeID, "commit", struct{}{}, &out)
	if err == nil || err.Error() != "peer refused: something else" || errors.As(err, new(peerLocked)) {
		t.Fatalf("another refusal: %v", err)
	}
	if got := askFailure(err); got != "something else" {
		t.Fatalf("another refusal in plan words: %q", got)
	}
}
