package privsep

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

func TestNetworkProcessCannotGrantItselfDetailedAccess(t *testing.T) {
	f := newFixture(t)
	peer := otherPeer(t, 9)
	if code, _ := f.do("POST", "/registry/add", f.add(peer)); code != 200 {
		t.Fatal("add failed")
	}
	current, err := federation.AccessFor(f.h.StateDir, peer.NodeID)
	if err != nil || current.Allow != (federation.Permissions{}) {
		t.Fatal("enrollment granted permission")
	}
	current.Allow = federation.Permissions{Inventory: true, Workloads: true}
	raw, err := json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"/registry/access", "/registry/view", "/access-set", "/registry/grant", "/registry/add"} {
		if code, _ := f.do("POST", url, raw); code == 200 {
			t.Fatalf("network process could set permissions via %s", url)
		}
	}
	path := "/registry/view?node=" + peer.NodeID + "&pin=" + peer.Fingerprint
	check := func(want string) {
		t.Helper()
		if code, body := f.do("GET", path, nil); code != 200 || strings.TrimSpace(string(body)) != want {
			t.Fatalf("wrong decision: %d", code)
		}
	}
	check("false")
	if err = federation.SetAccess(f.h.StateDir, current); err != nil {
		t.Fatal(err)
	}
	check("true")
	if code, _ := f.do("GET", path+"0", nil); code != 403 {
		t.Fatal("wrong pin accepted")
	}
	if err = federation.Revoke(f.h.StateDir, peer.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.do("GET", path, nil); code != 403 {
		t.Fatal("stale mirror accepted after revocation")
	}
}
