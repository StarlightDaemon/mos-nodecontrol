package agent

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
)

// The long-code setting reaches the network half, both pages show the same
// 10-digit code, and the main half records that it was used.
func TestSplitPairingWithTheLongCode(t *testing.T) {
	lan := newMemLAN()
	a := startSplit(t, lan, 5)
	b := startSplit(t, lan, 6, func(cfg *config.Config) { cfg.LongPairingCode = true })
	if _, err := local(t, a.cfg, http.MethodPost, "/pair", map[string]string{"action": "request", "address": b.ip.String()}); err != nil {
		t.Fatal("request:", err)
	}
	var id, code string
	waitFor(t, "the request to arrive", func() bool {
		if rs := pairingView(t, b.cfg); len(rs) == 1 {
			id, code = rs[0].ID, rs[0].Code
		}
		return id != ""
	})
	if !regexp.MustCompile(`^\d{3} \d{3} \d{4}$`).MatchString(code) {
		t.Fatalf("the approving server shows %q", code)
	}
	if _, err := local(t, b.cfg, http.MethodPost, "/pair", map[string]string{"action": "approve", "id": id}); err != nil {
		t.Fatal("approve:", err)
	}
	for _, n := range []*splitNode{a, b} {
		waitFor(t, "the length in the activity record", func() bool {
			all := clusterActivity(t, n.cfg, "local")
			return len(all.Nodes) == 1 && strings.Contains(recorded(all.Nodes[0]), ":administrator:10-digit code")
		})
	}
}
