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
// process that has been taken over. Until control messages were signed
// (D-041) two of them showed a gap and were skipped; they now run with every
// other test and the forgeries fail.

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
// on. Its answers carry no signature of the destination's root process, so
// the move stops at the first one: nothing is fenced, nothing is exported,
// and the source keeps the workload and may start it. (Before D-041 the move
// "finished" and the administrator's removal of the retained copy rested on
// the relay's word.)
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
	var ran []string
	a.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		ran = append(ran, op)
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
	err := a.s.move(context.Background(), workload, b.id.NodeID, uuid.NewString(), func(int, string) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "does not sign its control messages") {
		t.Fatalf("a move went on with unsigned answers: %v", err)
	}
	if len(asked) != 1 || asked[0] != "preflight" {
		t.Fatalf("the relay was asked %v; the move must stop at the first unsigned answer", asked)
	}
	if len(ran) != 1 || ran[0] != "source-check" {
		t.Fatalf("the source ran %v; nothing may be quarantined or exported", ran)
	}
	phase, _, err := a.s.ledger().Observation(workload)
	must(t, err)
	if phase != "owner" || !a.s.ledger().MayStart(workload) {
		t.Fatalf("the source lost the workload to a lie: phase %s", phase)
	}
	if b.s.ledger().MayStart(workload) {
		t.Fatal("a lying relay made the destination startable")
	}
}

// A taken-over network process can also send requests to its own main
// process in a paired server's name (docs/PRIVSEP.md). After an honest move
// from A to B, it asks A to take the workload back as if B had sent it,
// without B fencing anything. The archive is one it saw pass through during
// the honest move.
func TestForgedReturnMoveFromRelay(t *testing.T) {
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
	if prepCode != http.StatusForbidden || commitCode != http.StatusForbidden {
		t.Fatalf("forged prepare: %d %s; forged commit: %d %s", prepCode, prepBody, commitCode, commitBody)
	}
	if a.s.ledger().MayStart(workload) || !b.s.ledger().MayStart(workload) || aRuns || !bRuns {
		t.Errorf("the forged return changed who may start or what runs (A may start: %v, A runs: %v, B runs: %v)", a.s.ledger().MayStart(workload), aRuns, bRuns)
	}
	if _, now, after, err := a.s.ledger().Status(workload); err != nil || now != epoch || after != grant {
		t.Errorf("the forged return changed A's authority record: epoch %d, %+v, %v", now, after, err)
	}
}

// The same without any earlier move: B's network process asks B to receive a
// workload from A while A still runs it and never fenced it. The archive
// content is the attacker's choice, within B's profile limits.
func TestForgedInboundMoveFromRelay(t *testing.T) {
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
	if prepCode != http.StatusForbidden || commitCode != http.StatusForbidden {
		t.Fatalf("forged prepare: %d %s; forged commit: %d %s", prepCode, prepBody, commitCode, commitBody)
	}
	if !a.s.ledger().MayStart(workload) || b.s.ledger().MayStart(workload) || bRuns {
		t.Errorf("the forged move changed who may start or what runs (A may start: %v, B may start: %v, B runs: %v)", a.s.ledger().MayStart(workload), b.s.ledger().MayStart(workload), bRuns)
	}
	if phase, _, _, err := b.s.ledger().Status(workload); err != nil || phase != "" {
		t.Errorf("the forged move left an authority record on B: %q %v", phase, err)
	}
}
