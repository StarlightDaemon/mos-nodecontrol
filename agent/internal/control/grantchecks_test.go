package control

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/google/uuid"
)

// The checks a server makes on a correctly signed move request from a paired
// server (move.go, transfer and serveArchive). Each case passes every earlier
// check and is stopped by the one under test; each table has a case that is
// accepted, so the refusals come from the check and not from the harness.

// grantHosts gives a destination (a) and a source (b) with a third paired
// server (c). a's profile for workload names b. ops lists the native steps a
// ran.
func grantHosts(t *testing.T) (a, b, c testPeer, workload string, ops *[]string) {
	t.Helper()
	a, b, c = threePaired(t)
	workload = uuid.NewString()
	fixture(t, a, b, workload)
	must(t, os.Mkdir(a.s.ledger().Dir, 0o700))
	ran := []string{}
	a.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		ran = append(ran, op)
		if op == "target-check" {
			*out.(*migration.Target) = fixtureTarget
		}
		return nil
	}
	return a, b, c, workload, &ran
}

// grantOffer is the offer b sends a for one move of workload, with the guest
// as b's own profile describes it.
func grantOffer(a, b testPeer, workload string, epoch uint64) offer {
	g := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: b.id.NodeID, Destination: a.id.NodeID, Epoch: epoch}
	guest := migration.Guest{Architecture: "amd64", RequiredCPU: []string{}, Memory: 100, Archive: 4096, Expanded: 4096, Network: "guestnet",
		MAC: "02:00:00:00:00:01", Privileged: true, Backing: "directory", Features: []string{}}
	guest.ID, guest.Kind, guest.Name = workload, "lxc", "guest"
	return offer{Grant: g, Guest: guest}
}

func sendOffer(t *testing.T, a, b testPeer, path string, o offer) (int, string) {
	t.Helper()
	body, err := json.Marshal(o)
	must(t, err)
	return deliverMethod(a, "POST", b.id.NodeID, path, body, signAs(t, b, a, "POST", path, body))
}

func TestPreflightChecksTheGrantAndTheGuest(t *testing.T) {
	const authority = "authority" // migration.ErrAuthority and Refused both say it
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T, a, b testPeer, workload string) // optional
		epoch  uint64
		edit   func(o *offer, c testPeer)
		refuse string // "" means accepted
		probed bool   // the destination's own check ran before the refusal
	}{
		{name: "accepted", epoch: 2, edit: func(*offer, testPeer) {}},
		// A grant for another destination cannot be used to stage here.
		{name: "grant for another server", epoch: 2, edit: func(o *offer, c testPeer) { o.Grant.Destination = c.id.NodeID }, refuse: authority},
		// The transaction ID names files in the transfer folder: canonical UUIDs only.
		{name: "transaction not a canonical ID", epoch: 2, edit: func(o *offer, _ testPeer) { o.Grant.Transaction = strings.ToUpper(uuid.NewString()) }, refuse: authority},
		// Epoch 1 is the owner's adoption; every move raises it.
		{name: "epoch below two", epoch: 1, edit: func(*offer, testPeer) {}, refuse: authority},
		// The guest checked here must be the workload the grant moves.
		{name: "guest of another workload", epoch: 2, edit: func(o *offer, _ testPeer) { o.Guest.ID = uuid.NewString() }, refuse: authority},
		// The destination's profile decides the kind of workload it takes.
		{name: "another kind", epoch: 2, edit: func(o *offer, _ testPeer) { o.Guest.Kind = "compose" }, refuse: "different workload kind", probed: true},
		// Storage above the limits the destination saved is refused.
		{name: "larger unpacked data", epoch: 2, edit: func(o *offer, _ testPeer) { o.Guest.Expanded = 8192 }, refuse: "increase destination migration storage limits", probed: true},
		{name: "larger archive", epoch: 2, edit: func(o *offer, _ testPeer) { o.Guest.Archive = 8192 }, refuse: "increase destination migration storage limits", probed: true},
		// The placement evaluation's own refusal stops the move.
		{name: "ineligible placement", epoch: 2, edit: func(o *offer, _ testPeer) { o.Guest.Architecture = "arm64" }, refuse: "placement refused", probed: true},
		// A destination in maintenance takes no workload.
		{name: "destination in maintenance", epoch: 2, edit: func(*offer, testPeer) {}, refuse: "placement refused", probed: true,
			setup: func(t *testing.T, a, _ testPeer, _ string) {
				must(t, os.WriteFile(filepath.Join(a.s.Config.StateDir, "maintenance"), nil, 0o600))
			}},
		// A destination that owns the workload already never takes it again.
		{name: "destination owns it", epoch: 2, edit: func(*offer, testPeer) {}, refuse: "already holds a record", probed: true,
			setup: func(t *testing.T, a, _ testPeer, workload string) { must(t, a.s.ledger().Adopt(workload)) }},
		// After it gave the workload away, only a newer epoch comes back.
		{name: "epoch not newer than the record", epoch: 2, edit: func(*offer, testPeer) {}, refuse: "already holds a record", probed: true, setup: gaveAway},
		{name: "accepted back with a newer epoch", epoch: 3, edit: func(*offer, testPeer) {}, setup: gaveAway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b, c, workload, ops := grantHosts(t)
			if tc.setup != nil {
				tc.setup(t, a, b, workload)
			}
			phase, epoch, prior, err := a.s.ledger().Status(workload)
			must(t, err)
			o := grantOffer(a, b, workload, tc.epoch)
			tc.edit(&o, c)
			code, answer := sendOffer(t, a, b, "preflight", o)
			if tc.refuse == "" {
				if code != http.StatusOK || answer != "true" {
					t.Fatalf("refused: %d %s", code, answer)
				}
			} else if code == http.StatusOK || !strings.Contains(answer, tc.refuse) {
				t.Fatalf("not refused for %q: %d %s", tc.refuse, code, answer)
			}
			if probed := len(*ops) > 0; tc.refuse != "" && probed != tc.probed {
				t.Fatalf("native steps run before the refusal: %v", *ops)
			}
			if p, e, g, err := a.s.ledger().Status(workload); err != nil || p != phase || e != epoch || g != prior {
				t.Fatalf("the record changed: %s %d %+v (%v)", p, e, g, err)
			}
		})
	}
}

// gaveAway leaves a's record of workload relinquished to b at epoch 2.
func gaveAway(t *testing.T, a, b testPeer, workload string) {
	must(t, a.s.ledger().Adopt(workload))
	g := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: a.id.NodeID, Destination: b.id.NodeID, Epoch: 2}
	must(t, a.s.ledger().Fence(g, noRuntime{}))
	g.Digest = strings.Repeat("0", 64)
	_, err := a.s.ledger().Relinquish(b.id.NodeID, g)
	must(t, err)
}

// stagedArchive fences workload on n towards to and puts its archive in n's
// transfer folder. It returns the fenced grant.
func stagedArchive(t *testing.T, n, to testPeer, workload string, content []byte, quarantine error) migration.Grant {
	t.Helper()
	fixture(t, n, to, workload)
	must(t, os.MkdirAll(n.s.ledger().Dir, 0o700))
	must(t, n.s.ledger().Adopt(workload))
	g := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: n.id.NodeID, Destination: to.id.NodeID, Epoch: 2}
	if err := n.s.ledger().Fence(g, failingQuarantine{quarantine}); !errors.Is(err, quarantine) {
		t.Fatalf("fence: %v", err)
	}
	dir, err := mos.OpenPoolDir(n.s.Config.MountInfoPath, n.s.Config.PoolMountPath(), "transfers")
	must(t, err)
	defer dir.Close()
	must(t, os.WriteFile(filepath.Join(dir.Path(), stageKey(g)+".archive"), content, 0o600))
	return g
}

type failingQuarantine struct{ err error }

func (f failingQuarantine) Quarantine(migration.Grant) error { return f.err }
func (failingQuarantine) Prepare(migration.Grant) error      { return nil }

func TestPrepareChecksTheManifest(t *testing.T) {
	small, large := []byte("the archive"), []byte(strings.Repeat("x", 5000)) // the profile allows 4096 bytes
	digest := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	for _, tc := range []struct {
		name    string
		archive []byte
		grant   string // the digest the grant names
		refuse  string
	}{
		{name: "accepted", archive: small, grant: digest(small)},
		// The grant must bind the archive that is fetched and checked.
		{name: "grant names another archive", archive: small, grant: digest(large), refuse: "artifact exceeds approved manifest bounds"},
		// An archive larger than the saved limit is not fetched.
		{name: "archive above the saved limit", archive: large, grant: digest(large), refuse: "artifact exceeds approved manifest bounds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b, _, workload, _ := grantHosts(t)
			routeAll(a, b)
			fenced := stagedArchive(t, b, a, workload, tc.archive, nil)
			o := grantOffer(a, b, workload, 2)
			o.Grant = fenced
			o.Grant.Digest = tc.grant
			o.Manifest = artifact.Manifest{Length: int64(len(tc.archive)), SHA256: digest(tc.archive)}
			code, answer := sendOffer(t, a, b, "prepare", o)
			phase, _, _, err := a.s.ledger().Status(workload)
			must(t, err)
			if tc.refuse == "" {
				if code != http.StatusOK || answer != "true" || phase != "prepared" {
					t.Fatalf("refused: %d %s %s", code, answer, phase)
				}
				// The same request again (its answer was lost) is answered the same.
				if code, answer := sendOffer(t, a, b, "prepare", o); code != http.StatusOK || answer != "true" {
					t.Fatalf("repeated preparation refused: %d %s", code, answer)
				}
				return
			}
			if code == http.StatusOK || !strings.Contains(answer, tc.refuse) || phase != "" {
				t.Fatalf("not refused for %q: %d %s, record %q", tc.refuse, code, answer, phase)
			}
			received, _ := filepath.Glob(filepath.Join(a.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers", "*.incoming"))
			if len(received) != 0 {
				t.Fatalf("an archive was fetched: %v", received)
			}
		})
	}
}

func TestArchiveIsServedOnlyForTheFencedTransaction(t *testing.T) {
	for _, tc := range []struct {
		name       string
		quarantine error
		path       func(workload, txn string) string
		lock       bool
		served     bool
	}{
		{name: "accepted", path: func(w, x string) string { return "artifact/" + w + "/" + x }, served: true},
		// Only the transaction the record names, not another one of the same workload.
		{name: "another transaction", path: func(w, _ string) string { return "artifact/" + w + "/" + uuid.NewString() }},
		// Exactly a workload and a transaction, nothing after them.
		{name: "extra path segment", path: func(w, x string) string { return "artifact/" + w + "/" + x + "/" + x }},
		// Not before the workload is quarantined: a fence that did not finish serves nothing.
		{name: "fence not finished", quarantine: errors.New("quarantine failed"), path: func(w, x string) string { return "artifact/" + w + "/" + x }},
		// Not while workload controls are locked on the source.
		{name: "write access locked", lock: true, path: func(w, x string) string { return "artifact/" + w + "/" + x }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b, _ := threePaired(t)
			workload := uuid.NewString()
			g := stagedArchive(t, a, b, workload, []byte("the archive"), tc.quarantine)
			if tc.lock {
				a.s.Write = inventory.New("http://127.0.0.1/api/v1")
			}
			phase, _, _, err := a.s.ledger().Status(workload)
			must(t, err)
			path := tc.path(workload, g.Transaction)
			code, body := deliverMethod(a, "GET", b.id.NodeID, path, nil, signAs(t, b, a, "GET", path, nil))
			if served := code == http.StatusOK && body == "the archive"; served != tc.served {
				t.Fatalf("served %v: %d %s", served, code, body)
			}
			if after, _, _, err := a.s.ledger().Status(workload); err != nil || after != phase {
				t.Fatalf("the record changed: %s (%v)", after, err)
			}
		})
	}
}

// The destination confirms that a moved workload runs there only for the
// grant it accepted, with its activation receipt, and while MOS reports the
// container running (retention.go, verifyActivation). The source removes its
// retained copy on that answer.
func TestActivationIsConfirmedOnlyWhenItHappened(t *testing.T) {
	for _, tc := range []struct {
		name     string
		accepted bool   // the destination accepted the grant
		receipt  string // "" means none; "grant" means the grant's digest
		state    string // what MOS reports for the container
		moveOn   bool   // the destination starts another move of it meanwhile
		ok       bool
	}{
		{name: "accepted", accepted: true, receipt: "grant", state: "running", ok: true},
		// Prepared but never accepted: the workload is not the destination's yet.
		{name: "not accepted", receipt: "grant", state: "running"},
		// No receipt of the activation.
		{name: "no receipt", accepted: true, state: "running"},
		// A receipt for another archive.
		{name: "receipt of another archive", accepted: true, receipt: strings.Repeat("b", 64), state: "running"},
		// MOS does not report the container running.
		{name: "not running", accepted: true, receipt: "grant", state: "stopped"},
		// The record changed while MOS was asked: the answer is for the old one.
		{name: "record changed meanwhile", accepted: true, receipt: "grant", state: "running", moveOn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b, c := threePaired(t)
			workload := uuid.NewString()
			fixture(t, b, a, workload)
			must(t, os.Mkdir(b.s.ledger().Dir, 0o700))
			g := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: a.id.NodeID, Destination: b.id.NodeID, Epoch: 2, Digest: strings.Repeat("a", 64)}
			must(t, b.s.ledger().Prepare(g, noRuntime{}))
			if tc.accepted {
				must(t, b.s.ledger().Accept(a.id.NodeID, g))
			}
			stage := filepath.Join(b.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers")
			must(t, os.MkdirAll(stage, 0o700))
			if tc.receipt != "" {
				receipt := tc.receipt
				if receipt == "grant" {
					receipt = g.Digest
				}
				must(t, os.WriteFile(filepath.Join(stage, stageKey(g)+".activated"), []byte(receipt), 0o600))
			}
			next := migration.Grant{Transaction: uuid.NewString(), Workload: workload, Source: b.id.NodeID, Destination: c.id.NodeID, Epoch: 3}
			b.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", mosAnswer(func(r *http.Request) (*http.Response, error) {
				payload := "[]"
				if r.URL.Path == "/api/v1/lxc/containers" {
					payload = `[{"name":"guest","state":"` + tc.state + `"}]`
					if tc.moveOn {
						if err := b.s.ledger().Fence(next, noRuntime{}); err != nil {
							return nil, err
						}
					}
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(payload))}, nil
			}))
			must(t, b.s.Federation.Inventory.Unlock("fixture"))
			phase, _, _, err := b.s.ledger().Status(workload)
			must(t, err)
			grant, _ := json.Marshal(g)
			code, answer := deliverMethod(b, "POST", a.id.NodeID, "verify-activation", grant, signAs(t, a, b, "POST", "verify-activation", grant))
			if ok := code == http.StatusOK && answer == "true"; ok != tc.ok {
				t.Fatalf("confirmed %v: %d %s", ok, code, answer)
			}
			after, _, _, err := b.s.ledger().Status(workload)
			if tc.moveOn {
				phase = "fenced"
			}
			if err != nil || after != phase {
				t.Fatalf("the record is %s, was %s (%v)", after, phase, err)
			}
		})
	}
}
