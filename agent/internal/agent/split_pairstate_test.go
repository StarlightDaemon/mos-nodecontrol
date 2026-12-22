package agent

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

// Exercise the complete supervisor, worker, storage and notice paths using
// the in-memory network, temporary state and a simulated MOS socket.
func TestSplitFailedDeclineCannotReturnAfterWorkerRestart(t *testing.T) {
	lan := newMemLAN()
	a, b := startSplit(t, lan, 5), startSplit(t, lan, 6)
	if _, err := local(t, a.cfg, http.MethodPost, "/pair", map[string]string{"action": "request", "address": b.ip.String()}); err != nil {
		t.Fatal(err)
	}
	rows := pairingView(t, b.cfg)
	if len(rows) != 1 || rows[0].Code == "" {
		t.Fatal("no waiting request")
	}
	waitFor(t, "fixed pairing notice", func() bool { seen, _ := b.noticed(federation.PairNoticeMessage); return seen })
	if exposed, _ := b.noticed(rows[0].Code); exposed {
		t.Fatal("code sent to the simulated MOS notification socket")
	}
	// Prevent the authoritative rename, preserving the previous file for
	// a simulated worker restart after the storage incident.
	path := filepath.Join(b.cfg.StateDir, federation.PairingFile)
	if err := os.Rename(path, path+".before"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := local(t, b.cfg, http.MethodPost, "/pair", map[string]string{"action": "decline", "id": rows[0].ID}); err == nil ||
		!strings.Contains(err.Error(), "Pairing state could not be confirmed") || strings.Contains(err.Error(), b.cfg.StateDir) {
		t.Fatal("failed decision appeared successful or included a path", err)
	}
	if !federation.PairingLocked(b.cfg.StateDir) || !federation.PairingLocked(b.cfg.NetDir()) {
		t.Fatal("failed storage left active permission")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".before", path); err != nil {
		t.Fatal(err)
	}
	b.halves.all[0].Kill()
	waitFor(t, "replacement worker", func() bool {
		r, err := query(t, b.cfg)
		return err == nil && b.halves.count() == 2 && strings.HasPrefix(r.NetworkProcess, "running")
	})
	if len(pairingView(t, b.cfg)) != 0 {
		t.Fatal("declined request appeared again")
	}
	if _, err := local(t, b.cfg, http.MethodPost, "/pair", map[string]string{"action": "unlock"}); err != nil {
		t.Fatal(err)
	}
	if _, err := local(t, b.cfg, http.MethodPost, "/pair", map[string]string{"action": "approve", "id": rows[0].ID}); err == nil {
		t.Fatal("fresh permission revived a failed decision")
	}
	if peers, err := federation.Peers(b.cfg.StateDir); err != nil || len(peers) != 0 {
		t.Fatal("unexpected enrollment", err)
	}
}
