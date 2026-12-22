package privsep

import (
	"net/http"
	"os"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

// The registry is saved, then refreshing the network process's copy fails.
// The retry with the same address finds the registry already changed; it must
// still repair the copy before it answers, or the sender stops retrying while
// the network process keeps using the old address.
func TestHelperRepairsNetworkCopyOnRetry(t *testing.T) {
	f := newFixture(t)
	peer := otherPeer(t, 6)
	if code, _ := f.do("POST", "/registry/add", f.add(peer)); code != http.StatusOK {
		t.Fatal("peer not added")
	}
	if err := os.Chmod(f.h.MirrorDir, 0o500); err != nil {
		t.Fatal(err)
	}
	moved := "10.0.0.66:9443"
	code, _ := f.do("POST", "/registry/endpoint", moveBody(peer.Fingerprint, peer.NodeID, moved))
	if err := os.Chmod(f.h.MirrorDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if code == http.StatusOK {
		t.Skip("the copy could be written despite a read-only folder (running as root?)")
	}
	if saved, _ := federation.Peers(f.h.StateDir); saved[peer.Fingerprint].Endpoint != moved {
		t.Fatal("expected the registry to be saved before the copy failed")
	}
	code, out := f.do("POST", "/registry/endpoint", moveBody(peer.Fingerprint, peer.NodeID, moved))
	if code != http.StatusOK {
		t.Fatalf("retry: %d %s", code, out)
	}
	copied, err := federation.Peers(f.h.MirrorDir)
	if err != nil || copied[peer.Fingerprint].Endpoint != moved {
		t.Fatalf("acknowledged while the network copy still says %q (%v)", copied[peer.Fingerprint].Endpoint, err)
	}
}
