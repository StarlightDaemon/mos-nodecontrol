package agent

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
)

// Control messages are signed by the root processes (D-041). With both
// servers in two halves, a request's signature travels main half A ->
// network half A -> LAN -> network half B -> helper -> main half B, and the
// answer's signature all the way back. Each main half then holds a record of
// the other as a signer; a network half that dropped either signature would
// leave one of the two records empty.
func TestSplitAgentsCarryControlSignaturesBothWays(t *testing.T) {
	lan := newMemLAN()
	a, b := startSplit(t, lan, 5), startSplit(t, lan, 6)
	pairSplit(t, a, b)
	for _, n := range []*splitNode{a, b} {
		if _, err := os.Stat(filepath.Join(n.cfg.StateDir, control.SignersFile)); !os.IsNotExist(err) {
			t.Fatalf("a signer was recorded before any control message: %v", err)
		}
	}
	raw, err := local(t, a.cfg, http.MethodPost, "/control", map[string]string{"node": nodeID(t, b.cfg), "operation": "status"})
	if err != nil {
		t.Fatalf("control through both halves: %v (%s)", err, raw)
	}
	for _, pair := range [][2]*splitNode{{a, b}, {b, a}} {
		here, other := pair[0], pair[1]
		id, err := identity.Existing(other.cfg.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := os.ReadFile(filepath.Join(here.cfg.StateDir, control.SignersFile))
		if err != nil {
			t.Fatalf("no record of signers: a signature was lost on the way (%v)", err)
		}
		var record struct {
			Signers map[string]string `json:"signers"`
		}
		if json.Unmarshal(saved, &record) != nil || len(record.Signers) != 1 || record.Signers[id.NodeID] != id.Fingerprint {
			t.Fatalf("record of signers: %s", saved)
		}
		entries, err := os.ReadDir(here.cfg.NetDir())
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.Contains(e.Name(), "signers") {
				t.Fatalf("the network half's folder holds %s", e.Name())
			}
		}
	}
	// And again, now that each knows the other signs.
	if raw, err := local(t, b.cfg, http.MethodPost, "/control", map[string]string{"node": nodeID(t, a.cfg), "operation": "status"}); err != nil {
		t.Fatalf("control the other way: %v (%s)", err, raw)
	}
}
