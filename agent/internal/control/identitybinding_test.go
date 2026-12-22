package control

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/google/uuid"
)

// Identity binding (POSTLAB M6): a server that signs a control request
// correctly with its own key still cannot speak for another server. Each test
// sends a request signed by B, carried in B's name, whose body names C.

// signAs signs one control request the way from's root process does.
func signAs(t *testing.T, from, to testPeer, method, path string, body []byte) string {
	t.Helper()
	_, key, err := identity.Signer(from.s.Config.StateDir)
	must(t, err)
	nonce := b64([]byte(uuid.NewString())[:16])
	return "v1;k=" + b64(from.id.PublicKey) + ";n=" + nonce + ";s=" + b64(ed25519.Sign(key, requestText(from.id.NodeID, to.id.NodeID, method, path, nonce, body)))
}

func deliverMethod(n testPeer, method, caller, path string, body []byte, sig string) (int, string) {
	r := httptest.NewRequest(method, "/v1/control/"+path, bytes.NewReader(body))
	r.Header.Set(SignatureHeader, sig)
	w := httptest.NewRecorder()
	n.s.Peer(caller, w, r)
	return w.Code, strings.TrimSpace(w.Body.String())
}

func threePaired(t *testing.T) (a, b, c testPeer) {
	a, b, c = newPeer(t, 1), newPeer(t, 2), newPeer(t, 3)
	for _, x := range []testPeer{a, b, c} {
		for _, y := range []testPeer{a, b, c} {
			if x.id.NodeID != y.id.NodeID {
				pair(t, x, y)
			}
		}
	}
	return a, b, c
}

type noRuntime struct{}

func (noRuntime) Quarantine(migration.Grant) error { return nil }
func (noRuntime) Prepare(migration.Grant) error    { return nil }

// A command is for the server that receives it: a peer cannot have it
// forwarded to, or run in the name of, another server.
func TestSignedCommandForAnotherServerIsRefused(t *testing.T) {
	a, b, c := threePaired(t)
	own := statusOf(a.id.NodeID)
	if code, body := deliverMethod(a, "POST", b.id.NodeID, "command", own, signAs(t, b, a, "POST", "command", own)); code != http.StatusOK {
		t.Fatalf("B's own signed status request: %d %s", code, body)
	}
	other := statusOf(c.id.NodeID)
	code, body := deliverMethod(a, "POST", b.id.NodeID, "command", other, signAs(t, b, a, "POST", "command", other))
	if code == http.StatusOK || !strings.Contains(body, "forwarding") {
		t.Fatalf("a command naming C, signed by B: %d %s", code, body)
	}
}

// A move request's grant must name its sender as the source: B cannot offer
// A a workload in C's name, in any step, even with a correct signature.
func TestSignedMoveCannotNameAnotherSource(t *testing.T) {
	a, b, c := threePaired(t)
	workload := uuid.NewString()
	fixture(t, a, c, workload)
	must(t, os.Mkdir(a.s.ledger().Dir, 0700))
	g := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: c.id.NodeID, Destination: a.id.NodeID, Epoch: 2, Digest: strings.Repeat("0", 64)}
	o := offer{Grant: g}
	o.Guest.ID = workload
	body, _ := json.Marshal(o)
	for _, path := range []string{"preflight", "plan-placement", "prepare", "commit"} {
		code, answer := deliverMethod(a, "POST", b.id.NodeID, path, body, signAs(t, b, a, "POST", path, body))
		if code == http.StatusOK || !strings.Contains(answer, migration.ErrAuthority.Error()) {
			t.Fatalf("%s with C as source, signed by B: %d %s", path, code, answer)
		}
	}
	grant, _ := json.Marshal(g)
	if code, answer := deliverMethod(a, "POST", b.id.NodeID, "verify-activation", grant, signAs(t, b, a, "POST", "verify-activation", grant)); code == http.StatusOK || !strings.Contains(answer, migration.ErrAuthority.Error()) {
		t.Fatalf("verify-activation with C as source, signed by B: %d %s", code, answer)
	}
	if phase, _, _, err := a.s.ledger().Status(workload); err != nil || phase != "" {
		t.Fatalf("a request in C's name left an authority record: %q %v", phase, err)
	}
}

func TestSignedVMGrantRefusedByContainerProtocol(t *testing.T) {
	a, b, _ := threePaired(t)
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	g := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: b.id.NodeID, Destination: a.id.NodeID, Epoch: 2, Digest: strings.Repeat("1", 64), VM: true, KeepStopped: true}
	o := offer{Grant: g}
	o.Guest.ID = workload
	o.Guest.Kind = "lxc"
	for _, path := range []string{"preflight", "plan-placement", "prepare", "commit", "verify-activation"} {
		var data any = o
		if path == "verify-activation" {
			data = g
		}
		body, err := json.Marshal(data)
		must(t, err)
		code, answer := deliverMethod(a, "POST", b.id.NodeID, path, body, signAs(t, b, a, "POST", path, body))
		if code == http.StatusOK || !strings.Contains(answer, migration.ErrAuthority.Error()) {
			t.Fatalf("%s accepted a VM grant or consulted container state: %d %s", path, code, answer)
		}
	}
	if phase, _, _, err := a.s.ledger().Inspect(workload); err != nil || phase != "" {
		t.Fatal("unexpected authority created")
	}
}

// A fenced workload's archive goes only to the destination of its grant.
func TestArchiveGoesOnlyToTheGrantsDestination(t *testing.T) {
	a, b, c := threePaired(t)
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	must(t, os.Mkdir(a.s.ledger().Dir, 0700))
	must(t, a.s.ledger().Adopt(workload))
	g := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: a.id.NodeID, Destination: b.id.NodeID, Epoch: 2, Digest: strings.Repeat("0", 64)}
	must(t, a.s.ledger().Fence(g, noRuntime{}))
	_, _, fenced, err := a.s.ledger().Status(workload)
	must(t, err)
	dir, err := mos.OpenPoolDir(a.s.Config.MountInfoPath, a.s.Config.PoolMountPath(), "transfers")
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir.Path(), stageKey(fenced)+".archive"), []byte("the archive"), 0o600))
	dir.Close()
	path := "artifact/" + workload + "/" + g.Transaction
	if code, body := deliverMethod(a, "GET", c.id.NodeID, path, nil, signAs(t, c, a, "GET", path, nil)); code != http.StatusNotFound {
		t.Fatalf("C asked for the archive meant for B: %d %s", code, body)
	}
	if code, body := deliverMethod(a, "GET", b.id.NodeID, path, nil, signAs(t, b, a, "GET", path, nil)); code != http.StatusOK || body != "the archive" {
		t.Fatalf("B, the destination, did not get the archive: %d %s", code, body)
	}
}

// A server that asks to be disconnected removes only its own link.
func TestSignedDisconnectRemovesOnlyTheSender(t *testing.T) {
	a, b, c := threePaired(t)
	body := disconnectBody(t, b, a)
	code, answer := deliverMethod(a, "POST", b.id.NodeID, "disconnect", body, signAs(t, b, a, "POST", "disconnect", body))
	if code != http.StatusOK {
		t.Fatalf("B's signed disconnect: %d %s", code, answer)
	}
	if _, _, err := a.s.Federation.Client(c.id.NodeID); err != nil {
		t.Fatalf("B's disconnect removed C's link too: %v", err)
	}
	if _, _, err := a.s.Federation.Client(b.id.NodeID); err == nil {
		t.Fatal("B's disconnect left B linked")
	}
}
