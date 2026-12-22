package federation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// A node ID stays tied to the key it was first enrolled with (D-041). The
// case that matters: with pairing unlocked, a server is removed and the same
// node ID is enrolled again under another key.
func TestNodeIDCannotComeBackUnderAnotherKey(t *testing.T) {
	dir := testutil.TempDir(t)
	node, other := "7b8a2f52-6f0c-4c58-9f0e-2b3f4e5d6c7a", "0c1d2e3f-4a5b-4c6d-8e7f-a1b2c3d4e5f6"
	first, second := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	if err := SetPairingLock(dir, false); err != nil {
		t.Fatal(err)
	}
	reg := FileRegistry{Dir: dir}
	if _, err := os.Stat(filepath.Join(dir, NodeKeysFile)); !os.IsNotExist(err) {
		t.Fatal("a record before any change")
	}
	if err := reg.Add(Peer{NodeID: node, Fingerprint: first, Endpoint: "10.0.0.6:9443"}, PairingWindowID(dir)); err != nil {
		t.Fatal(err)
	}
	if pin, err := NodeKey(dir, node); err != nil || pin != first {
		t.Fatalf("%q %v", pin, err)
	}
	// Removed (by an administrator, by the other server, or taken back as a
	// refused introduction) and enrolled again with the same key: fine.
	if err := Revoke(dir, first); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(Peer{NodeID: node, Fingerprint: first, Endpoint: "10.0.0.6:9443"}, PairingWindowID(dir)); err != nil {
		t.Fatalf("the same server could not be enrolled again: %v", err)
	}
	if err := Revoke(dir, first); err != nil {
		t.Fatal(err)
	}
	// The same node ID under another key: refused on every way in.
	impostor := Peer{NodeID: node, Fingerprint: second, Endpoint: "10.0.0.7:9443"}
	if err := reg.Add(impostor, PairingWindowID(dir)); err == nil || !strings.Contains(err.Error(), "another key") {
		t.Fatalf("enrolled under another key: %v", err)
	}
	// An introducer must be enrolled for the introduced way in.
	introducer := Peer{NodeID: other, Fingerprint: strings.Repeat("ef", 32), Endpoint: "10.0.0.8:9443"}
	if err := reg.Add(introducer, PairingWindowID(dir)); err != nil {
		t.Fatal(err)
	}
	impostor.IntroducedBy = introducer.Fingerprint
	if _, err := reg.AddIntroduced(impostor, PairingWindowID(dir)); err == nil {
		t.Fatal("introduced under another key")
	}
	peers, err := Peers(dir)
	if err != nil || len(peers) != 1 {
		t.Fatalf("%v %v", peers, err)
	}
	// The key that is on record is not free for another node ID either
	// (the registry never allowed one key twice), and the record is private.
	st, err := os.Stat(filepath.Join(dir, NodeKeysFile))
	if err != nil || st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("%v %v", st, err)
	}
	if err := reg.Add(Peer{NodeID: "11111111-2222-4333-8444-555555555555", Fingerprint: first, Endpoint: impostor.Endpoint}, PairingWindowID(dir)); err == nil {
		t.Fatal("a retired key changed its server ID")
	}
	// A damaged record refuses every new server; it is never read as empty.
	if err := os.WriteFile(filepath.Join(dir, NodeKeysFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(Peer{NodeID: "11111111-2222-4333-8444-555555555555", Fingerprint: strings.Repeat("12", 32), Endpoint: "10.0.0.9:9443"}, PairingWindowID(dir)); err == nil {
		t.Fatal("a server was enrolled with a damaged record of node keys")
	}
}

// A state folder from 0.9.15 has a registry and no record. The first change
// records every server that is enrolled, so the server that is removed in
// that very change is protected too.
func TestNodeKeysAreTakenFromAnExistingRegistry(t *testing.T) {
	dir := testutil.TempDir(t)
	node := "7b8a2f52-6f0c-4c58-9f0e-2b3f4e5d6c7a"
	first, second := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	if err := os.WriteFile(filepath.Join(dir, RegistryFile), []byte(`{"version":2,"peers":{"`+first+`":{"node_id":"`+node+`","fingerprint":"`+first+`","endpoint":"10.0.0.6:9443","added":1700000000}},"consumed":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Revoke(dir, first); err != nil {
		t.Fatal(err)
	}
	if pin, err := NodeKey(dir, node); err != nil || pin != first {
		t.Fatalf("the removed server was not recorded: %q %v", pin, err)
	}
	if err := SetPairingLock(dir, false); err != nil {
		t.Fatal(err)
	}
	if err := (FileRegistry{Dir: dir}).Add(Peer{NodeID: node, Fingerprint: second, Endpoint: "10.0.0.7:9443"}, PairingWindowID(dir)); err == nil {
		t.Fatal("the removed server's node ID was enrolled under another key")
	}
}
