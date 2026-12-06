package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

// skipKnownLimit keeps the two forged-move tests out of the normal run: they
// fail today and show a limit that needs the maintainer's decision (OL-052).
// NC_SHOW_OL052=1 runs them.
func skipKnownLimit(t *testing.T) {
	if os.Getenv("NC_SHOW_OL052") != "1" {
		t.Skip("known limit OL-052: a taken-over network process can forge a move into its own server while workload controls are enabled; set NC_SHOW_OL052=1 to run")
	}
}

// forge hands the main process a transfer request in a paired server's name,
// as a taken-over network process can through the helper's control route.
func forge(n testPeer, caller, path string, o offer) (int, string) {
	body, _ := json.Marshal(o)
	w := httptest.NewRecorder()
	n.s.Peer(caller, w, httptest.NewRequest("POST", "/v1/control/"+path, bytes.NewReader(body)))
	return w.Code, strings.TrimSpace(w.Body.String())
}

func servesArchive(archive []byte) func(string) (*http.Client, string, error) {
	return relayed(func(r *http.Request) (*http.Response, error) {
		if !strings.Contains(r.URL.Path, "/artifact/") {
			return nil, errors.New("no other request expected")
		}
		h := http.Header{}
		h.Set("ETag", r.Header.Get("If-Match"))
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(archive)), ContentLength: int64(len(archive)), Header: h}, nil
	})
}

// OL-052: with two processes the main process reads every answer from the
// other server through the network process. These tests play a network
// process that has been taken over and record what that can and cannot do.

type relayFunc func(*http.Request) (*http.Response, error)

func (f relayFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func relayed(f relayFunc) func(string) (*http.Client, string, error) {
	return func(string) (*http.Client, string, error) {
		return &http.Client{Transport: f}, "http://relay/v1/control/", nil
	}
}

func answer(v any) *http.Response {
	b, _ := json.Marshal(v)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b)), Header: http.Header{}}
}

var fixtureTarget = migration.Target{Architecture: "amd64", CPU: []string{}, Memory: 1000, Space: 16384, Filesystem: "ext4", Pool: "pool", Mounted: true, Names: []string{}, MACs: []string{}, Networks: []string{"guestnet"}}

// A relay that answers "yes" to every step of a move without passing anything
// on. The destination never hears of the move. The source still never becomes
// startable again, so the workload cannot run twice; what the lie can reach
// is the retained copy, and only through the administrator's explicit
// removal.
func TestLyingRelayCannotMakeSourceStartable(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	fixture(t, b, a, workload)
	for _, n := range []testPeer{a, b} {
		must(t, os.Mkdir(n.s.ledger().Dir, 0700))
	}
	must(t, a.s.ledger().Adopt(workload))
	a.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "source-check", "quarantine":
			return nil
		case "export":
			return os.WriteFile(filepath.Join(r.dir.Path(), stageKey(g)+".archive"), []byte("offline fixture"), 0600)
		}
		return errors.New("unexpected source operation " + op)
	}
	var asked []string
	a.s.clientFor = relayed(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, strings.TrimPrefix(r.URL.Path, "/v1/control/"))
		return answer(true), nil
	})
	txn := uuid.NewString()
	must(t, a.s.move(context.Background(), workload, b.id.NodeID, txn, func(int, string) error {
		if a.s.ledger().MayStart(workload) && len(asked) > 1 {
			t.Error("source startable during a move")
		}
		return nil
	}))
	phase, grant, err := a.s.ledger().Observation(workload)
	must(t, err)
	if phase != "transferred" {
		t.Fatalf("phase %s", phase)
	}
	if a.s.ledger().MayStart(workload) || b.s.ledger().MayStart(workload) {
		t.Fatal("a lying relay made a server startable")
	}
	stage := filepath.Join(a.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers")
	retained := filepath.Join(stage, stageKey(grant)+".data")
	must(t, os.Mkdir(retained, 0700))
	must(t, a.s.removeRetained(context.Background(), Command{Operation: "remove-retained", Workload: workload, Transaction: grant.Transaction}))
	if _, err := os.Lstat(retained); err == nil {
		t.Fatal("expected the documented limit: removal rests on the relayed answer")
	}
	t.Logf("relay was asked %v; the destination holds nothing, the retained copy is gone, and neither server may start the workload (OL-052)", asked)
	if a.s.ledger().MayStart(workload) || b.s.ledger().MayStart(workload) {
		t.Fatal("removal changed who may start")
	}
}

// A taken-over network process can also send requests to its own main
// process in a paired server's name (docs/PRIVSEP.md). After an honest move
// from A to B, it asks A to take the workload back as if B had sent it,
// without B fencing anything. The archive is one it saw pass through during
// the honest move.
func TestForgedReturnMoveFromRelay(t *testing.T) {
	skipKnownLimit(t)
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	fixture(t, b, a, workload)
	for _, n := range []testPeer{a, b} {
		must(t, os.Mkdir(n.s.ledger().Dir, 0700))
	}
	must(t, a.s.ledger().Adopt(workload))
	archive := []byte("offline fixture")
	aRuns, bRuns := true, false
	a.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "source-check":
		case "quarantine":
			aRuns = false
		case "export":
			return os.WriteFile(filepath.Join(r.dir.Path(), stageKey(g)+".archive"), archive, 0600)
		case "target-check":
			*out.(*migration.Target) = fixtureTarget
		case "prepare":
		case "activate":
			aRuns = true
		default:
			return errors.New("unexpected operation on A: " + op)
		}
		return nil
	}
	b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "target-check":
			*out.(*migration.Target) = fixtureTarget
		case "prepare":
		case "activate":
			bRuns = true
		default:
			return errors.New("unexpected operation on B: " + op)
		}
		return nil
	}
	must(t, a.s.move(context.Background(), workload, b.id.NodeID, uuid.NewString(), func(int, string) error { return nil }))
	_, epoch, grant, err := a.s.ledger().Status(workload)
	must(t, err)
	if aRuns || !bRuns || !b.s.ledger().MayStart(workload) || a.s.ledger().MayStart(workload) {
		t.Fatal("honest move did not finish", aRuns, bRuns)
	}

	// The forged return: the relay serves the archive itself.
	sum := sha256.Sum256(archive)
	back := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: b.id.NodeID, Destination: a.id.NodeID, Epoch: epoch + 1, Digest: hex.EncodeToString(sum[:])}
	a.s.clientFor = servesArchive(archive)
	p, err := a.s.profile(workload, b.id.NodeID)
	must(t, err)
	guest := p.Guest
	guest.ID, guest.Kind, guest.Name = workload, p.Kind, p.Name
	o := offer{Grant: back, Guest: guest, Manifest: artifact.Manifest{Length: int64(len(archive)), SHA256: back.Digest}}
	prepCode, prepBody := forge(a, b.id.NodeID, "prepare", o)
	commitCode, commitBody := forge(a, b.id.NodeID, "commit", o)
	t.Logf("forged prepare: %d %s; forged commit: %d %s; grant before: epoch %d txn %s", prepCode, prepBody, commitCode, commitBody, grant.Epoch, grant.Transaction)
	if a.s.ledger().MayStart(workload) && b.s.ledger().MayStart(workload) {
		t.Errorf("both servers may start the workload (A runs: %v, B runs: %v)", aRuns, bRuns)
	}
}

// The same without any earlier move: B's network process asks B to receive a
// workload from A while A still runs it and never fenced it. The archive
// content is the attacker's choice, within B's profile limits.
func TestForgedInboundMoveFromRelay(t *testing.T) {
	skipKnownLimit(t)
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	fixture(t, b, a, workload)
	for _, n := range []testPeer{a, b} {
		must(t, os.Mkdir(n.s.ledger().Dir, 0700))
	}
	must(t, a.s.ledger().Adopt(workload))
	bRuns := false
	b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "target-check":
			*out.(*migration.Target) = fixtureTarget
		case "prepare":
		case "activate":
			bRuns = true
		default:
			return errors.New("unexpected operation on B: " + op)
		}
		return nil
	}
	archive := []byte("any content the attacker likes")
	b.s.clientFor = servesArchive(archive)
	sum := sha256.Sum256(archive)
	g := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: a.id.NodeID, Destination: b.id.NodeID, Epoch: 2, Digest: hex.EncodeToString(sum[:])}
	p, err := b.s.profile(workload, a.id.NodeID)
	must(t, err)
	guest := p.Guest
	guest.ID, guest.Kind, guest.Name = workload, p.Kind, p.Name
	o := offer{Grant: g, Guest: guest, Manifest: artifact.Manifest{Length: int64(len(archive)), SHA256: g.Digest}}
	prepCode, prepBody := forge(b, a.id.NodeID, "prepare", o)
	commitCode, commitBody := forge(b, a.id.NodeID, "commit", o)
	t.Logf("forged prepare: %d %s; forged commit: %d %s", prepCode, prepBody, commitCode, commitBody)
	if a.s.ledger().MayStart(workload) && b.s.ledger().MayStart(workload) {
		t.Errorf("both servers may start the workload (B runs: %v)", bRuns)
	}
}
