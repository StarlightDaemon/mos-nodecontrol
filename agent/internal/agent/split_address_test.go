package agent

import (
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
)

// A paired server gets a new LAN address while it runs (a new DHCP lease).
// Its network half notices, the main half saves the new address, and the
// other server follows after checking it, with an entry in its record. No
// one pairs again, and neither main half touches the network.
func TestSplitServerFollowsAnAddressChange(t *testing.T) {
	lan := newMemLAN()
	a, b := startSplit(t, lan, 5), startSplit(t, lan, 6)
	pairSplit(t, a, b)
	idB, _ := identity.Existing(b.cfg.StateDir)
	before, _ := federation.Peers(a.cfg.StateDir)

	b.setIP(netip.AddrFrom4([4]byte{10, 0, 0, 77}))
	waitFor(t, "the moved server to save its new address", func() bool {
		r, err := query(t, b.cfg)
		return err == nil && r.ClusterAddress == "10.0.0.77:9443"
	})
	waitFor(t, "the other server to follow", func() bool {
		peers, _ := federation.Peers(a.cfg.StateDir)
		return peers[idB.Fingerprint].Endpoint == "10.0.0.77:9443"
	})
	after, _ := federation.Peers(a.cfg.StateDir)
	want := before[idB.Fingerprint]
	want.Endpoint = "10.0.0.77:9443"
	if len(after) != 1 || after[idB.Fingerprint] != want {
		t.Fatalf("registry: %+v", after)
	}
	waitFor(t, "the moved server to be reachable at its new address", func() bool {
		raw, err := local(t, a.cfg, http.MethodGet, "/federation", nil)
		var rows []federation.Observation
		return err == nil && json.Unmarshal(raw, &rows) == nil && len(rows) == 1 && rows[0].Reachable && rows[0].Peer.Endpoint == "10.0.0.77:9443"
	})
	waitFor(t, "the change in the activity record", func() bool {
		all := clusterActivity(t, a.cfg, "local")
		return len(all.Nodes) == 1 && strings.Contains(recorded(all.Nodes[0]), "address-changed:peer:")
	})
	// The moved server did not record a change of its own peers.
	if all := clusterActivity(t, b.cfg, "local"); strings.Contains(recorded(all.Nodes[0]), "address-changed") {
		t.Fatal("the moved server recorded an address change for the other one")
	}
}

// A paired server that cannot be reached when the address changes is told
// later: the moved server keeps trying, without LAN announcements to help.
func TestSplitServerIsToldOnceItIsBack(t *testing.T) {
	lan := newMemLAN()
	quiet := func(cfg *config.Config) { cfg.Discovery = false }
	a, b := startSplit(t, lan, 5, quiet), startSplit(t, lan, 6, quiet)
	pairSplit(t, a, b)
	idB, _ := identity.Existing(b.cfg.StateDir)
	lan.block(a.endpoint(), true)
	b.setIP(netip.AddrFrom4([4]byte{10, 0, 0, 77}))
	waitFor(t, "the moved server to save its new address", func() bool {
		r, err := query(t, b.cfg)
		return err == nil && r.ClusterAddress == "10.0.0.77:9443"
	})
	if peers, _ := federation.Peers(a.cfg.StateDir); peers[idB.Fingerprint].Endpoint != "10.0.0.6:9443" {
		t.Fatalf("an unreachable server changed its registry: %+v", peers)
	}
	lan.block(a.endpoint(), false)
	waitFor(t, "the other server to be told after it came back", func() bool {
		peers, _ := federation.Peers(a.cfg.StateDir)
		return peers[idB.Fingerprint].Endpoint == "10.0.0.77:9443"
	})
}
