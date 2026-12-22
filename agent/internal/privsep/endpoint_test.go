package privsep

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

func moveBody(pin, node, endpoint string) []byte {
	raw, _ := json.Marshal(map[string]string{"pin": pin, "node": node, "endpoint": endpoint})
	return raw
}

// The network process may give an enrolled server a new address and nothing
// else: no new server, no other key, no address outside a private LAN. The
// main process writes the registry and the activity entry itself.
func TestHelperMovesOnlyAnEnrolledServersAddress(t *testing.T) {
	f := newFixture(t)
	log := audit.New("run")
	f.h.Audit = log.Add
	peer, stranger := otherPeer(t, 6), otherPeer(t, 7)
	if code, _ := f.do("POST", "/registry/add", f.add(peer)); code != http.StatusOK {
		t.Fatal("peer not added")
	}
	for name, body := range map[string][]byte{
		"a server that is not enrolled": moveBody(stranger.Fingerprint, stranger.NodeID, "10.0.0.8:9443"),
		"another node ID":               moveBody(peer.Fingerprint, stranger.NodeID, "10.0.0.8:9443"),
		"this server's own key":         moveBody(f.id.Fingerprint, f.id.NodeID, "10.0.0.8:9443"),
		"a public address":              moveBody(peer.Fingerprint, peer.NodeID, "203.0.113.9:9443"),
		"a host name":                   moveBody(peer.Fingerprint, peer.NodeID, "nas.example:9443"),
		"no port":                       moveBody(peer.Fingerprint, peer.NodeID, "10.0.0.8"),
		"a path":                        moveBody(peer.Fingerprint, peer.NodeID, "/etc/passwd"),
		"an extra field":                []byte(`{"pin":"` + peer.Fingerprint + `","node":"` + peer.NodeID + `","endpoint":"10.0.0.8:9443","introduced_by":"x"}`),
		"not JSON":                      []byte("pin=" + peer.Fingerprint),
		"too long":                      moveBody(peer.Fingerprint, peer.NodeID, strings.Repeat("1", 5000)),
	} {
		if code, _ := f.do("POST", "/registry/endpoint", body); code == http.StatusOK {
			t.Errorf("accepted: %s", name)
		}
	}
	peers, _ := federation.Peers(f.h.StateDir)
	if len(peers) != 1 || peers[peer.Fingerprint] != peer {
		t.Fatalf("registry changed by refused requests: %+v", peers)
	}
	if n := len(log.Since("", 0, 0).Entries); n != 1 { // the server-added entry
		t.Fatalf("%d entries after refused requests", n)
	}

	// The same address is not a change and leaves no entry.
	code, out := f.do("POST", "/registry/endpoint", moveBody(peer.Fingerprint, peer.NodeID, peer.Endpoint))
	if code != http.StatusOK || !strings.Contains(string(out), "false") {
		t.Fatalf("same address: %d %s", code, out)
	}
	// A new one is written to the registry and to the network process's copy,
	// also while pairing is locked (D-028).
	if err := federation.SetPairingLock(f.h.StateDir, true); err != nil {
		t.Fatal(err)
	}
	code, out = f.do("POST", "/registry/endpoint", moveBody(peer.Fingerprint, peer.NodeID, "10.0.0.66:9443"))
	if code != http.StatusOK || !strings.Contains(string(out), "true") {
		t.Fatalf("move: %d %s", code, out)
	}
	want := peer
	want.Endpoint = "10.0.0.66:9443"
	for _, dir := range []string{f.h.StateDir, f.h.MirrorDir} {
		peers, err := federation.Peers(dir)
		if err != nil || len(peers) != 1 || peers[peer.Fingerprint] != want {
			t.Fatalf("%s: %+v %v", dir, peers, err)
		}
	}
	entries := log.Since("", 0, 0).Entries
	last := entries[len(entries)-1]
	if len(entries) != 2 || last.Kind != audit.AddressChanged || last.Actor != audit.Peer || last.Subject != peer.Fingerprint {
		t.Fatalf("recorded: %+v", entries)
	}
}

// Address changes are paced by the main process too.
func TestHelperPacesAddressChanges(t *testing.T) {
	f := newFixture(t)
	now := time.Unix(1_800_000_000, 0)
	f.h.Now = func() time.Time { return now }
	peer := otherPeer(t, 6)
	if code, _ := f.do("POST", "/registry/add", f.add(peer)); code != http.StatusOK {
		t.Fatal("peer not added")
	}
	accepted := 0
	for i := 0; i < 200; i++ {
		endpoint := fmt.Sprintf("10.0.0.%d:9443", 100+i%10)
		if code, _ := f.do("POST", "/registry/endpoint", moveBody(peer.Fingerprint, peer.NodeID, endpoint)); code == http.StatusOK {
			accepted++
		}
	}
	if accepted == 0 || accepted > 50 {
		t.Fatalf("%d of 200 changes in one instant accepted", accepted)
	}
	now = now.Add(10 * time.Second)
	if code, _ := f.do("POST", "/registry/endpoint", moveBody(peer.Fingerprint, peer.NodeID, "10.0.0.202:9443")); code != http.StatusOK {
		t.Fatal("no change accepted after a pause")
	}
}

// A paired server's own cluster address is replaced only when the server no
// longer has the saved one and does have the new one.
func TestHelperReplacesOnlyALostAddress(t *testing.T) {
	f := newFixture(t)
	assigned := []string{"10.0.0.5:9443"}
	f.h.Assigned = func() ([]string, error) { return assigned, nil }
	if code, _ := f.do("PUT", "/state/address", []byte("10.0.0.5:9443")); code != http.StatusOK {
		t.Fatal("first address refused")
	}
	if code, _ := f.do("POST", "/registry/add", f.add(otherPeer(t, 6))); code != http.StatusOK {
		t.Fatal("peer not added")
	}
	saved := func() string { return federation.ListenAddress(f.h.StateDir, "") }
	// Still assigned: no change, whatever is asked.
	if code, _ := f.do("PUT", "/state/address", []byte("10.0.0.44:9443")); code == http.StatusOK || saved() != "10.0.0.5:9443" {
		t.Fatal("a paired server's address was replaced while it still had it")
	}
	// Lost, but the new one is not this server's either.
	assigned = []string{"10.0.0.44:9443"}
	if code, _ := f.do("PUT", "/state/address", []byte("10.0.0.99:9443")); code == http.StatusOK || saved() != "10.0.0.5:9443" {
		t.Fatal("an address this server does not have was saved")
	}
	if code, _ := f.do("PUT", "/state/address", []byte("10.0.0.44:9443")); code != http.StatusOK || saved() != "10.0.0.44:9443" {
		t.Fatalf("the new address was refused: %d, saved %s", code, saved())
	}
	if got := federation.ListenAddress(f.h.MirrorDir, ""); got != "10.0.0.44:9443" {
		t.Fatalf("the network process's copy says %q", got)
	}
	// Without a way to list the interfaces nothing is replaced.
	f.h.Assigned = nil
	if code, _ := f.do("PUT", "/state/address", []byte("10.0.0.45:9443")); code == http.StatusOK {
		t.Fatal("replaced without checking the interfaces")
	}
}
