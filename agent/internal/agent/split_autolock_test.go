package agent

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// The automatic pairing lock, end to end (OL-030, D-039): the main process
// decides and writes the lock, the record says the server did it, the status
// says when and why, and an unlock starts the period again.

// quickAutoLock makes agents started in this test look for a due lock every
// 30 ms instead of every 30 seconds.
func quickAutoLock(t *testing.T) {
	t.Helper()
	old := defaultAutoLockEvery
	defaultAutoLockEvery = 30 * time.Millisecond
	t.Cleanup(func() { defaultAutoLockEvery = old })
}

// expired saves the setting with a period that ended long ago.
func expired(t *testing.T, dir string, minutes int) {
	t.Helper()
	if err := federation.SetAutoLock(dir, minutes, time.Now().Add(-time.Duration(minutes+10)*time.Minute)); err != nil {
		t.Fatal(err)
	}
}

func checkAutoLocked(t *testing.T, n *splitNode, minutes int) {
	t.Helper()
	waitFor(t, "the server to lock pairing by itself", func() bool { return federation.PairingLocked(n.cfg.StateDir) })
	waitFor(t, "the status to say so", func() bool {
		r, err := query(t, n.cfg)
		return err == nil && r.PairingAutoLock != nil && r.PairingAutoLock.LockedAt != ""
	})
	r, err := query(t, n.cfg)
	if err != nil {
		t.Fatal(err)
	}
	v := r.PairingAutoLock
	if v.Minutes != minutes || v.LockedAfter != minutes || v.At != "" || v.Problem != "" {
		t.Fatalf("status after the automatic lock: %+v", v)
	}
	if at, err := time.Parse(time.RFC3339, v.LockedAt); err != nil || time.Since(at) > time.Minute || time.Since(at) < -time.Minute {
		t.Fatalf("locked at %q", v.LockedAt)
	}
	// Recorded once, as done by the server, not an administrator.
	waitFor(t, "the activity entry", func() bool {
		return strings.Contains(recorded(clusterActivity(t, n.cfg, "local").Nodes[0]), "pairing-locked:server:automatic")
	})
	time.Sleep(150 * time.Millisecond) // several more looks
	all := recorded(clusterActivity(t, n.cfg, "local").Nodes[0])
	if strings.Count(all, "pairing-locked") != 1 || strings.Contains(all, "pairing-locked:administrator") {
		t.Fatalf("activity: %s", all)
	}
}

func TestSplitAutoLockLocksWhenThePeriodIsOver(t *testing.T) {
	quickAutoLock(t)
	lan := newMemLAN()
	// An explicitly enabled introduction window stays open after its first
	// direct link, so the inactivity setting can still close it.
	a, b := startSplit(t, lan, 5, func(cfg *config.Config) { cfg.AcceptIntroductions = true }), startSplit(t, lan, 6)

	// Off by default: nothing in the status, nothing happens.
	time.Sleep(120 * time.Millisecond)
	if r, err := query(t, a.cfg); err != nil || r.PairingAutoLock != nil || federation.PairingLocked(a.cfg.StateDir) {
		t.Fatalf("default: %+v %v", r.PairingAutoLock, err)
	}

	expired(t, a.cfg.StateDir, 5)
	checkAutoLocked(t, a, 5)

	// It is the real lock: the network half refuses a pairing request from
	// the other server, and starts none itself.
	if _, err := local(t, b.cfg, http.MethodPost, "/pair", map[string]string{"action": "request", "address": a.ip.String()}); err == nil {
		waitFor(t, "the request to be refused as locked", func() bool {
			raw, err := local(t, b.cfg, http.MethodGet, "/pairing", nil)
			return err == nil && strings.Contains(string(raw), "locked")
		})
	} else if !strings.Contains(err.Error(), "lock") {
		t.Fatal("request to a locked server:", err)
	}
	if peers, _ := federation.Peers(a.cfg.StateDir); len(peers) != 0 {
		t.Fatal("a locked server gained a peer")
	}
	if _, err := local(t, a.cfg, http.MethodPost, "/pair", map[string]string{"action": "request", "address": b.ip.String()}); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatal("a locked server started a pairing:", err)
	}

	// The administrator unlocks: the period starts again from now, so the
	// server does not lock itself again at the next look.
	if _, err := local(t, a.cfg, http.MethodPost, "/pair", map[string]string{"action": "unlock"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // six looks
	if federation.PairingLocked(a.cfg.StateDir) {
		t.Fatal("the server locked itself again right after the unlock")
	}
	r, err := query(t, a.cfg)
	if err != nil || r.PairingAutoLock == nil {
		t.Fatal(r.PairingAutoLock, err)
	}
	at, err := time.Parse(time.RFC3339, r.PairingAutoLock.At)
	if err != nil || r.PairingAutoLock.LockedAt != "" || time.Until(at) < 4*time.Minute || time.Until(at) > 6*time.Minute {
		t.Fatalf("after the unlock: %+v", r.PairingAutoLock)
	}

	// Now unlocked, the two can pair, and the new link is untouched by a
	// later automatic lock.
	pairSplit(t, a, b)
	waitFor(t, "both sides to hold the link", func() bool {
		pa, _ := federation.Peers(a.cfg.StateDir)
		pb, _ := federation.Peers(b.cfg.StateDir)
		return len(pa) == 1 && len(pb) == 1
	})
	// A pairing a moment ago: even a setting whose own start is long past
	// does not lock, because the period runs from the last server added.
	expired(t, a.cfg.StateDir, 5)
	time.Sleep(200 * time.Millisecond)
	if federation.PairingLocked(a.cfg.StateDir) {
		t.Fatal("locked less than the period after the last pairing")
	}
	r, _ = query(t, a.cfg)
	if at, err := time.Parse(time.RFC3339, r.PairingAutoLock.At); err != nil || time.Until(at) < 4*time.Minute || time.Until(at) > 6*time.Minute {
		t.Fatalf("with a fresh pairing: %+v", r.PairingAutoLock)
	}
	if peers, _ := federation.Peers(a.cfg.StateDir); len(peers) != 1 {
		t.Fatal("the link changed")
	}
}

// The same in one process (privilege separation switched off).
func TestSingleProcessAutoLock(t *testing.T) {
	quickAutoLock(t)
	cfg := testConfig(t)
	start(t, cfg, Options{})
	waitHealthy(t, cfg)
	if err := federation.SetPairingLock(cfg.StateDir, false); err != nil {
		t.Fatal(err)
	}
	expired(t, cfg.StateDir, 15)
	waitFor(t, "the server to lock pairing by itself", func() bool { return federation.PairingLocked(cfg.StateDir) })
	waitFor(t, "the activity entry", func() bool {
		return strings.Contains(recorded(clusterActivity(t, cfg, "local").Nodes[0]), "pairing-locked:server:automatic")
	})
	waitFor(t, "the status", func() bool {
		r, err := query(t, cfg)
		return err == nil && r.PairingAutoLock != nil && r.PairingAutoLock.LockedAfter == 15 && r.PairingAutoLock.LockedAt != ""
	})
	if _, err := local(t, cfg, http.MethodPost, "/pair", map[string]string{"action": "unlock"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if federation.PairingLocked(cfg.StateDir) {
		t.Fatal("locked itself again right after the unlock")
	}
	all := recorded(clusterActivity(t, cfg, "local").Nodes[0])
	if strings.Count(all, "pairing-locked") != 1 || !strings.Contains(all, "pairing-unlocked:administrator") {
		t.Fatalf("activity: %s", all)
	}
}

// A setting file that cannot be read never locks anything, and the status
// says that the setting is damaged.
func TestAutoLockDamagedSettingIsReported(t *testing.T) {
	quickAutoLock(t)
	cfg := testConfig(t)
	start(t, cfg, Options{})
	waitHealthy(t, cfg)
	if err := federation.SetPairingLock(cfg.StateDir, false); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, filepath.Join(cfg.StateDir, federation.AutoLockFile), "{")
	time.Sleep(150 * time.Millisecond)
	if federation.PairingLocked(cfg.StateDir) {
		t.Fatal("a damaged setting locked pairing")
	}
	r, err := query(t, cfg)
	if err != nil || r.PairingAutoLock == nil || r.PairingAutoLock.Problem == "" {
		t.Fatalf("%+v %v", r.PairingAutoLock, err)
	}
}
