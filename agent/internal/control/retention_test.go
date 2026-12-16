package control

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

// The source keeps a moved workload's data until its administrator removes
// it, and removes it only once the destination has confirmed that the
// workload runs there, and only from the pool it fenced it on
// (retention.go, removeRetained).

// movedAway runs one real move of guest from a to b and leaves retained data
// on a. It returns the grant and the retained folder.
func movedAway(t *testing.T) (a, b testPeer, workload string, grant migration.Grant, retained string) {
	t.Helper()
	a, b = twoPaired(t)
	workload = uuid.NewString()
	fixture(t, a, b, workload)
	fixture(t, b, a, workload)
	for _, n := range []testPeer{a, b} {
		must(t, os.Mkdir(n.s.ledger().Dir, 0o700))
	}
	must(t, a.s.ledger().Adopt(workload))
	a.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		if op == "export" {
			return os.WriteFile(filepath.Join(r.dir.Path(), stageKey(g)+".archive"), []byte("offline fixture"), 0o600)
		}
		return nil
	}
	b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		if op == "target-check" {
			*out.(*migration.Target) = fixtureTarget
		}
		return nil
	}
	must(t, a.s.move(context.Background(), workload, b.id.NodeID, uuid.NewString(), func(int, string) error { return nil }))
	phase, grant, err := a.s.ledger().Observation(workload)
	must(t, err)
	if phase != "transferred" || !b.s.ledger().MayStart(workload) || a.s.ledger().MayStart(workload) {
		t.Fatalf("the move did not finish: %s", phase)
	}
	retained = filepath.Join(a.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers", stageKey(grant)+".data")
	must(t, os.Mkdir(retained, 0o700))
	return a, b, workload, grant, retained
}

// activeOnB gives b what an honest "the workload runs here" needs: the
// activation receipt and MOS reporting the container running.
func activeOnB(t *testing.T, b testPeer, grant migration.Grant) {
	t.Helper()
	stage := filepath.Join(b.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers")
	must(t, os.WriteFile(filepath.Join(stage, stageKey(grant)+".activated"), []byte(grant.Digest), 0o600))
	b.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", mosAnswer(func(r *http.Request) (*http.Response, error) {
		payload := "[]"
		if r.URL.Path == "/api/v1/lxc/containers" {
			payload = `[{"name":"guest","state":"running"}]`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(payload))}, nil
	}))
	must(t, b.s.Federation.Inventory.Unlock("fixture"))
}

func stillThere(t *testing.T, a testPeer, workload, retained string) {
	t.Helper()
	if _, err := os.Lstat(retained); err != nil {
		t.Fatalf("the retained data is gone: %v", err)
	}
	if phase, _, _ := a.s.ledger().Observation(workload); phase != "transferred" {
		t.Fatalf("phase %s", phase)
	}
}

// B's root process itself answers "no" to the activation check, signed: the
// data stays.
func TestRetainedDataStaysWhenTheDestinationDoesNotConfirm(t *testing.T) {
	a, b, workload, grant, retained := movedAway(t)
	_, key, err := identity.Signer(b.s.Config.StateDir)
	must(t, err)
	tapped(t, a, func(x *exchange) {
		if x.path != "verify-activation" {
			return
		}
		sig, ok := parseSignature(x.signature, true)
		if !ok {
			t.Error("the activation check went unsigned")
			return
		}
		x.status, x.answer = http.StatusOK, []byte("false\n")
		text := answerText(b.id.NodeID, a.id.NodeID, "POST", "verify-activation", sig.nonce, x.body, x.status, x.answer)
		x.answerSig = "v1;k=" + b64(b.id.PublicKey) + ";s=" + b64(ed25519.Sign(key, text))
	})
	cleanup := Command{Operation: "remove-retained", Workload: workload, Transaction: grant.Transaction}
	if err := a.s.removeRetained(context.Background(), cleanup); err == nil || !strings.HasPrefix(err.Error(), "the destination did not confirm that it runs this workload, so no retained data was deleted.") {
		t.Fatalf("removal after a signed \"no\" from the destination: %v", err)
	}
	stillThere(t, a, workload, retained)
}

// interactiveSession is a MOS login the plugin re-checks with MOS before
// each write; check runs at that moment.
func interactiveSession(t *testing.T, check func()) *inventory.Adapter {
	t.Helper()
	claims, _ := json.Marshal(map[string]any{"role": "admin", "id": 1, "username": "admin", "exp": time.Now().Add(time.Hour).Unix()})
	token := "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".c2ln"
	session := inventory.WithTransport("http://127.0.0.1/api/v1", mosAnswer(func(r *http.Request) (*http.Response, error) {
		check()
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}))
	must(t, session.UseSession(token))
	return session
}

// The pool is taken away after the destination confirmed and the transfer
// folder was opened, just before the removal: nothing is removed. Once the
// pool is back, the removal goes through.
func TestRetainedDataStaysWhenThePoolIsNotMounted(t *testing.T) {
	a, b, workload, grant, retained := movedAway(t)
	activeOnB(t, b, grant)
	mounts, err := os.ReadFile(a.s.Config.MountInfoPath)
	must(t, err)
	fields := strings.Fields(string(mounts))
	other := strings.Replace(string(mounts), fields[0]+" ", fields[0]+"9 ", 1)
	unlocked := a.s.Write
	a.s.Write = interactiveSession(t, func() { must(t, os.WriteFile(a.s.Config.MountInfoPath, []byte(other), 0o600)) })
	cleanup := Command{Operation: "remove-retained", Workload: workload, Transaction: grant.Transaction}
	if err := a.s.removeRetained(context.Background(), cleanup); err == nil || !strings.Contains(err.Error(), "("+a.s.Config.PoolMountPath()+") is not mounted, or is not the one this step opened, so no retained data was deleted") {
		t.Fatalf("removal with the pool gone: %v", err)
	}
	stillThere(t, a, workload, retained)
	must(t, os.WriteFile(a.s.Config.MountInfoPath, mounts, 0o600))
	a.s.Write = unlocked
	must(t, a.s.removeRetained(context.Background(), cleanup))
	if _, err := os.Lstat(retained); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the retained data is still there after a confirmed removal: %v", err)
	}
}
