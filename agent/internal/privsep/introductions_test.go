package privsep

import (
	"net/http"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

func TestRegistryIntroductionCannotRestoreRemovedLink(t *testing.T) {
	f := newFixture(t)
	introducer, peer := otherPeer(t, 6), otherPeer(t, 7)
	post := func(raw []byte, want int, reason string) {
		t.Helper()
		code, body := f.do("POST", "/registry/add", raw)
		if code != want || (reason != "" && string(body) != reason) {
			t.Fatalf("registry returned %d, want %d %s", code, want, reason)
		}
	}
	post(f.add(introducer), http.StatusOK, "")
	peer.IntroducedBy = introducer.Fingerprint
	stale := f.add(peer)
	for _, locked := range []bool{true, false} {
		if err := f.h.SetLock(locked); err != nil {
			t.Fatal(err)
		}
	}
	post(stale, http.StatusConflict, "locked")
	post(f.add(peer), http.StatusOK, "")
	if err := federation.Revoke(f.h.StateDir, peer.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if err := f.h.Seed(); err != nil {
		t.Fatal(err)
	}
	post(f.add(peer), http.StatusConflict, "direct-required")
	for _, dir := range []string{f.h.StateDir, f.h.MirrorDir} {
		list, err := federation.Peers(dir)
		if err != nil || len(list) != 1 || list[introducer.Fingerprint].NodeID != introducer.NodeID {
			t.Fatal("automatic restoration or stale network mirror", err)
		}
	}
	peer.IntroducedBy = ""
	post(f.add(peer), http.StatusOK, "")
	if access, err := federation.AccessFor(f.h.StateDir, peer.NodeID); err != nil || access.Allow != (federation.Permissions{}) {
		t.Fatal("fresh direct link has control permissions", err)
	}
}
