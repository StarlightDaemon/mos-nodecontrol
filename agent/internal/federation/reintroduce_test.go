package federation

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the real introduction handler, a persisted removal, a fresh
// window and direct approval with independent in-memory agents.
func TestRemovedLinkNeedsDirectPairingAfterRestart(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start(), newLANNode(t, l, "nas-c", 7).start()
	pair(t, b, a)
	offer := func() int {
		status, _ := rawCall(t, a, b, http.MethodPost, "/v1/peers/introduce", introBody(t, c.id.NodeID, c, c.endpoint))
		return status
	}
	if offer() != http.StatusOK || b.peers()[c.id.Fingerprint].IntroducedBy != a.id.Fingerprint {
		t.Fatal("initial introduction missing")
	}
	granted, err := AccessFor(b.dir, c.id.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	granted.Allow = Permissions{Inventory: true, Workloads: true}
	if err = SetAccess(b.dir, granted); err != nil {
		t.Fatal(err)
	}
	if err = Revoke(b.dir, c.id.Fingerprint); err != nil {
		t.Fatal(err)
	}
	b.lock(true)
	b.restart()
	b.lock(false)
	if status := offer(); status != http.StatusConflict || !b.said("An introduction cannot restore a removed link") {
		t.Fatal("removed link restored or unexplained refusal", status)
	}
	if len(b.peers()) != 1 || !linked(a, b) {
		t.Fatal("other link changed")
	}
	if _, err = AccessFor(b.dir, c.id.NodeID); !errors.Is(err, ErrNotEnrolled) {
		t.Fatal("removed grants returned")
	}
	// Only the original direct partners should be involved in rejoining.
	b.stop()
	b.build()
	b.view.Pair.AcceptIntroductions = false
	b.start()
	pair(t, c, b)
	current, err := AccessFor(b.dir, c.id.NodeID)
	if err != nil || current.Allow != (Permissions{}) || current.Review == granted.Review || b.peers()[c.id.Fingerprint].IntroducedBy != "" {
		t.Fatal("direct pairing inherited stale permissions or introducer")
	}
}

func TestIntroductionRequiresCurrentIntroducerWindowAndHistory(t *testing.T) {
	a, b, c, d := newNode(t, 1), newNode(t, 2), newNode(t, 3), newNode(t, 4)
	now := time.Now()
	enroll(t, a, b, now)
	enroll(t, d, b, now)
	reg := FileRegistry{Dir: b.dir}
	window := PairingWindowID(b.dir)
	peer := Peer{NodeID: c.id.NodeID, Fingerprint: c.id.Fingerprint, Endpoint: c.endpoint, IntroducedBy: a.id.Fingerprint}
	if err := reg.Add(peer, window); !errors.Is(err, ErrDirectRequired) {
		t.Fatal("direct path accepted introduction")
	}
	for _, lock := range []bool{true, false} {
		if err := SetPairingLock(b.dir, lock); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reg.AddIntroduced(peer, window); !errors.Is(err, errLocked) {
		t.Fatal("old window accepted", err)
	}
	window = PairingWindowID(b.dir)
	if err := Revoke(b.dir, a.id.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.AddIntroduced(peer, window); !errors.Is(err, ErrNotEnrolled) {
		t.Fatal("old introducer accepted", err)
	}
	peer.IntroducedBy = d.id.Fingerprint
	if already, err := reg.AddIntroduced(peer, window); err != nil || already {
		t.Fatal("new introduction refused", err)
	}
	if already, err := reg.AddIntroduced(peer, window); err != nil || !already {
		t.Fatal("repeat changed a current link", err)
	}
	if removed, err := reg.RemoveIntroduced(peer.Fingerprint, peer.NodeID, peer.IntroducedBy); err != nil || !removed {
		t.Fatal("provisional link not withdrawn", err)
	}
	for _, candidate := range []Peer{
		peer,
		{NodeID: a.id.NodeID, Fingerprint: c.id.Fingerprint, Endpoint: c.endpoint, IntroducedBy: d.id.Fingerprint},
		{NodeID: newNode(t, 5).id.NodeID, Fingerprint: c.id.Fingerprint, Endpoint: c.endpoint, IntroducedBy: d.id.Fingerprint},
		{NodeID: c.id.NodeID, Fingerprint: strings.Repeat("ab", 32), Endpoint: c.endpoint, IntroducedBy: d.id.Fingerprint},
	} {
		if _, err := reg.AddIntroduced(candidate, window); !errors.Is(err, ErrDirectRequired) {
			t.Fatal("former identity restored", err)
		}
	}
}

func TestIntroductionRequiresPrivateHistory(t *testing.T) {
	for _, reason := range []string{"missing", "open", "hardlink", "null", "extra", "oversized", "duplicate", "partial"} {
		t.Run(reason, func(t *testing.T) {
			a, b, c := newNode(t, 1), newNode(t, 2), newNode(t, 3)
			enroll(t, a, b, time.Now())
			allow := linkReview(t, b, a)
			allow.Allow = Permissions{Inventory: true, Workloads: true, Terminal: true}
			if err := SetAccess(b.dir, allow); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(b.dir, NodeKeysFile)
			var err error
			switch reason {
			case "missing":
				err = os.Rename(path, path+".aside")
			case "open":
				err = os.Chmod(path, 0644)
			case "hardlink":
				err = os.Link(path, path+".link")
			case "null":
				err = os.WriteFile(path, []byte(`{"version":1,"keys":null}`), 0600)
			case "duplicate":
				err = os.WriteFile(path, []byte(`{"version":1,"keys":{},"keys":{"`+a.id.NodeID+`":"`+a.id.Fingerprint+`"}}`), 0600)
			case "partial":
				err = os.WriteFile(path, []byte(`{"version":1,"keys":{}}`), 0600)
			case "extra":
				var raw []byte
				raw, err = os.ReadFile(path)
				if err == nil {
					err = os.WriteFile(path, append(raw, '{', '}'), 0600)
				}
			case "oversized":
				err = os.Truncate(path, 300<<10)
			}
			if err != nil {
				t.Fatal(err)
			}
			peer := Peer{NodeID: c.id.NodeID, Fingerprint: c.id.Fingerprint, Endpoint: c.endpoint, IntroducedBy: a.id.Fingerprint}
			if _, err = (FileRegistry{Dir: b.dir}).AddIntroduced(peer, PairingWindowID(b.dir)); err == nil {
				t.Fatal("missing or damaged history accepted")
			}
			if list, err := Peers(b.dir); err != nil || len(list) != 1 {
				t.Fatal("refusal modified the registry")
			}
			peer.IntroducedBy = ""
			if err = (FileRegistry{Dir: b.dir}).Add(peer, PairingWindowID(b.dir)); err == nil {
				t.Fatal("direct addition replaced incomplete history")
			}
			reduced := linkReview(t, b, a)
			reduced.Allow.Terminal = false
			changed := reduced
			changed.Allow.Deploy = true
			if SetAccess(b.dir, changed) == nil {
				t.Fatal("exchanged one control permission for another during recovery")
			}
			if err = SetAccess(b.dir, reduced); err != nil || linkReview(t, b, a).Allow != reduced.Allow {
				t.Fatal("could not revoke a single permission", err)
			}
			if err = SuspendRemote(b.dir); err != nil || linkReview(t, b, a).Allow != (Permissions{Inventory: true}) {
				t.Fatal("identity recovery prevented emergency suspension", err)
			}
			again := linkReview(t, b, a)
			again.Allow.Workloads = true
			if SetAccess(b.dir, again) == nil {
				t.Fatal("control permissions increased during identity recovery")
			}
			if err = Revoke(b.dir, a.id.Fingerprint); err != nil {
				t.Fatal("identity recovery prevented removal", err)
			}
			if list, err := Peers(b.dir); err != nil || len(list) != 0 {
				t.Fatal("failed to revoke")
			}
			if reason == "missing" {
				if _, err = os.Lstat(path); !os.IsNotExist(err) {
					t.Fatal("missing history silently recreated")
				}
			}
		})
	}
}
