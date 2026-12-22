package privsep

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

type pairingReply string

func (p pairingReply) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(p)))}, nil
}

func TestPairingRequiresExplicitAcknowledgement(t *testing.T) {
	for _, reply := range []string{"", "false", "true false", `"true"`, "true" + strings.Repeat(" ", 60) + "false", "true\n"} {
		client := &Client{http: &http.Client{Transport: pairingReply(reply)}}
		err := client.Saved(federation.PairingFile, federation.EmptyPairingState())
		if (err == nil) != (reply == "true\n") {
			t.Fatalf("incorrect acknowledgment for %q", reply)
		}
	}
}

func TestWorkerCopyHasNoAccessOrUsedInvitations(t *testing.T) {
	f := newFixture(t)
	peer := otherPeer(t, 6)
	if code, _ := f.do("POST", "/registry/add", f.add(peer)); code != 200 {
		t.Fatal("setup", code)
	}
	access, err := federation.AccessFor(f.h.StateDir, peer.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	access.Allow = federation.Permissions{Inventory: true, Terminal: true}
	if err = federation.SetAccess(f.h.StateDir, access); err != nil {
		t.Fatal(err)
	}
	access, err = federation.AccessFor(f.h.StateDir, peer.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.h.StateDir, federation.RegistryFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]json.RawMessage
	if err = json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	state["consumed"] = json.RawMessage(`{"private-replay-state":10000}`)
	raw, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err = f.h.Refresh(); err != nil {
		t.Fatal(err)
	}
	mirror, err := os.ReadFile(filepath.Join(f.h.MirrorDir, federation.RegistryFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"access", "terminal", "private-replay-state", access.Review} {
		if bytes.Contains(mirror, []byte(word)) {
			t.Fatal("private authorization state in working copy")
		}
	}
	peers, err := federation.Peers(f.h.MirrorDir)
	if err != nil || peers[peer.Fingerprint] != peer {
		t.Fatal("peer missing or changed")
	}
	saved, err := federation.AccessFor(f.h.StateDir, peer.NodeID)
	if err != nil || saved != access {
		t.Fatal("authoritative access changed")
	}
}

func TestHelperPairingFailureClosesWindowUntilFreshUnlock(t *testing.T) {
	for _, failure := range []string{"state", "mirror", "delivery"} {
		t.Run(failure, func(t *testing.T) {
			f := newFixture(t)
			old := f.add(otherPeer(t, 6))
			if failure == "delivery" {
				f.h.InterruptPairing()
			} else {
				dir := f.h.StateDir
				if failure == "mirror" {
					dir = f.h.MirrorDir
				}
				path := filepath.Join(dir, federation.PairingFile)
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				if code, _ := f.do("PUT", "/state/pairing", federation.EmptyPairingState()); code != http.StatusInternalServerError {
					t.Fatal("failed write confirmed", code)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if !federation.PairingLocked(f.h.StateDir) || !federation.PairingLocked(f.h.MirrorDir) {
				t.Fatal("failed write left enrollment open")
			}
			// A stale permission on disk cannot clear the supervision failure.
			if err := federation.SetPairingLock(f.h.StateDir, false); err != nil {
				t.Fatal(err)
			}
			if err := f.h.Seed(); err != nil || !federation.PairingLocked(f.h.MirrorDir) {
				t.Fatal("restart lost refusal", err)
			}
			fresh := otherPeer(t, 7)
			raw, _ := json.Marshal(addRequest{Peer: fresh, Window: federation.PairingWindowID(f.h.StateDir)})
			if code, _ := f.do("POST", "/registry/add", raw); code != http.StatusConflict {
				t.Fatal("new enrollment without recovery")
			}
			if err := f.h.SetLock(false); err != nil {
				t.Fatal(err)
			}
			if code, _ := f.do("POST", "/registry/add", old); code == 200 {
				t.Fatal("earlier permit survived")
			}
			if code, _ := f.do("POST", "/registry/add", f.add(fresh)); code != 200 {
				t.Fatal("fresh permit unusable", code)
			}
		})
	}
}

func TestHelperNeverSeedsUnrelatedContent(t *testing.T) {
	for _, name := range []string{federation.PairingFile, federation.RegistryFile, federation.AddressFile, federation.LockFile} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			marker := []byte("unrelated-private-test-data")
			target := filepath.Join(f.h.StateDir, "fixture")
			if err := os.WriteFile(target, marker, 0600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(f.h.StateDir, name)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			err := f.h.Seed()
			if name == federation.PairingFile || name == federation.LockFile {
				if err != nil || !federation.PairingLocked(f.h.MirrorDir) {
					t.Fatal("bad enrollment record did not close", err)
				}
			} else if err == nil {
				t.Fatal("accepted untrusted record")
			}
			if result, _ := os.ReadFile(filepath.Join(f.h.MirrorDir, name)); bytes.Contains(result, marker) {
				t.Fatal("unrelated content entered worker")
			}
			if result, _ := os.ReadFile(target); !bytes.Equal(result, marker) {
				t.Fatal("target changed")
			}
		})
	}
}
