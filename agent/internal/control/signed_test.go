package control

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

// Signed control messages (OL-052, D-041). Each test plays what a network
// process that has been taken over can do: it sees and carries every control
// message, and it can hand its own root process any request in a paired
// server's name.

// deliver hands a root process one request the way its network process
// does: the caller's node ID, a path, a body and, when given, a signature.
func deliver(n testPeer, caller, path string, body []byte, sig string) (int, string, http.Header) {
	r := httptest.NewRequest("POST", "/v1/control/"+path, bytes.NewReader(body))
	if sig != "" {
		r.Header.Set(SignatureHeader, sig)
	}
	w := httptest.NewRecorder()
	n.s.Peer(caller, w, r)
	return w.Code, strings.TrimSpace(w.Body.String()), w.Header()
}

func statusOf(node string) []byte {
	b, _ := json.Marshal(Command{Node: node, Operation: "status"})
	return b
}

func signersOf(t *testing.T, n testPeer) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(n.s.Config.StateDir, SignersFile))
	if os.IsNotExist(err) {
		return map[string]string{}
	}
	must(t, err)
	var saved struct {
		Version int               `json:"version"`
		Signers map[string]string `json:"signers"`
	}
	must(t, json.Unmarshal(raw, &saved))
	if saved.Version != 1 {
		t.Fatalf("version %d", saved.Version)
	}
	return saved.Signers
}

// tapped passes requests on to the real server and lets the test see and
// change what goes by, as the network process in the middle could.
type exchange struct {
	path      string
	signature string
	body      []byte
	answer    []byte
	answerSig string
	status    int
}

func tapped(t *testing.T, n testPeer, change func(*exchange)) *[]exchange {
	seen := &[]exchange{}
	real := n.s.clientFor
	n.s.clientFor = func(node string) (*http.Client, string, error) {
		c, base, err := real(node)
		if err != nil {
			return nil, "", err
		}
		inner := c.Transport
		c.Transport = relayFunc(func(r *http.Request) (*http.Response, error) {
			var body []byte
			if r.Body != nil {
				body, _ = io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
			}
			resp, err := inner.RoundTrip(r)
			if err != nil {
				return nil, err
			}
			answer, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			x := exchange{path: strings.TrimPrefix(r.URL.Path, "/v1/control/"), signature: r.Header.Get(SignatureHeader), body: body, answer: answer, answerSig: resp.Header.Get(AnswerHeader), status: resp.StatusCode}
			*seen = append(*seen, x)
			if change != nil {
				change(&x)
			}
			resp.StatusCode = x.status
			resp.Header.Del(AnswerHeader)
			if x.answerSig != "" {
				resp.Header.Set(AnswerHeader, x.answerSig)
			}
			resp.Body = io.NopCloser(bytes.NewReader(x.answer))
			resp.ContentLength = int64(len(x.answer))
			return resp, nil
		})
		return c, base, nil
	}
	t.Cleanup(func() { n.s.clientFor = real })
	return seen
}

func twoPaired(t *testing.T) (a, b testPeer) {
	a, b = newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	return a, b
}

// What is signed can never be mistaken for what the helper signs for the
// network process: a TLS handshake (64 spaces first) or one JSON object.
func TestControlSignatureTextIsItsOwnShape(t *testing.T) {
	a, b := uuid.NewString(), uuid.NewString()
	for _, text := range [][]byte{
		requestText(a, b, "POST", "commit", "bm9uY2U", []byte(`{"x":1}`)),
		answerText(a, b, "POST", "commit", "bm9uY2U", []byte(`{"x":1}`), 200, []byte("true\n")),
	} {
		if !bytes.HasPrefix(text, []byte("mos-nodecontrol control ")) {
			t.Fatalf("%q", text)
		}
		if json.Valid(text) || text[0] == '{' || text[0] == ' ' || bytes.Count(text, []byte("\n")) < 6 {
			t.Fatalf("the signed text could be mistaken for another signed shape: %q", text)
		}
	}
	if bytes.Equal(requestText(a, b, "POST", "commit", "n", nil), requestText(b, a, "POST", "commit", "n", nil)) {
		t.Fatal("sender and recipient are not told apart")
	}
	if bytes.Equal(requestText(a, b, "POST", "commit", "n", nil), answerText(a, b, "POST", "commit", "n", nil, 200, nil)[:len(requestText(a, b, "POST", "commit", "n", nil))]) {
		t.Fatal("a request text is the start of an answer text")
	}
	for _, bad := range []string{"", "v1", "v2;k=AA;n=AA;s=AA", "v1;k=AA;n=AA;s=AA", "v1;k=;n=;s=", strings.Repeat("v1;", 300), "v1;k=" + b64(make([]byte, 32)) + ";n=" + b64(make([]byte, 16)) + ";s=" + b64(make([]byte, 63)),
		"v1;k=" + b64(make([]byte, 32)) + ";n=" + b64(make([]byte, 15)) + ";s=" + b64(make([]byte, 64)), "v1;n=" + b64(make([]byte, 16)) + ";k=" + b64(make([]byte, 32)) + ";s=" + b64(make([]byte, 64))} {
		if _, ok := parseSignature(bad, true); ok {
			t.Fatalf("accepted the header %q", bad)
		}
	}
	for path := range signedOnly {
		if unsignedAnswerOK[path] {
			t.Fatalf("%s is in both lists", path)
		}
	}
}

// The first signed message from a server is remembered by the root process.
// From then on nothing unsigned is taken in that server's name, in either
// direction, and the refusal is written to the activity record once.
func TestAServerThatHasSignedIsNeverTakenUnsignedAgain(t *testing.T) {
	a, b := twoPaired(t)
	var record []string
	a.s.Audit = func(kind, actor, subject, detail string) {
		record = append(record, kind+"|"+actor+"|"+subject+"|"+detail)
	}
	if len(signersOf(t, a)) != 0 || len(signersOf(t, b)) != 0 {
		t.Fatal("a signer was recorded before any message")
	}
	// Before any signed message, an unsigned read-only request is answered
	// as 0.9.15 answers it.
	if code, body, _ := deliver(a, b.id.NodeID, "command", statusOf(a.id.NodeID), ""); code != 200 {
		t.Fatalf("an unsigned status request from a server that never signed: %d %s", code, body)
	}
	var status map[string]any
	must(t, b.s.rpc(context.Background(), a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "status"}, &status))
	if got := signersOf(t, a); len(got) != 1 || got[b.id.NodeID] != b.id.Fingerprint {
		t.Fatalf("the receiving server recorded %v", got)
	}
	if got := signersOf(t, b); len(got) != 1 || got[a.id.NodeID] != a.id.Fingerprint {
		t.Fatalf("the asking server recorded %v", got)
	}
	st, err := os.Stat(filepath.Join(a.s.Config.StateDir, SignersFile))
	must(t, err)
	if st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("the record of signers is readable by others: %v", st.Mode())
	}

	// Unsigned requests in B's name are now refused, whatever they ask.
	for _, path := range []string{"command", "preflight", "plan-placement", "verify-activation", "placement-proof", "disconnect", "prepare", "commit", "placement", "compose-placement"} {
		if code, body, _ := deliver(a, b.id.NodeID, path, statusOf(a.id.NodeID), ""); code != http.StatusForbidden {
			t.Fatalf("unsigned %s after B signed: %d %s", path, code, body)
		}
	}
	r := httptest.NewRequest("GET", "/v1/control/artifact/"+uuid.NewString()+"/"+uuid.NewString(), nil)
	w := httptest.NewRecorder()
	a.s.Peer(b.id.NodeID, w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("unsigned archive request after B signed: %d", w.Code)
	}
	if peers := signersOf(t, a); len(peers) != 1 {
		t.Fatalf("%v", peers)
	}
	// Unsigned answers in A's name are refused by B, also for the requests
	// where a server that never signed may answer unsigned.
	b.s.clientFor = relayed(func(*http.Request) (*http.Response, error) { return answer(map[string]any{"maintenance": false}), nil })
	for _, path := range []string{"command", "disconnect", "preflight", "verify-activation"} {
		var out any
		err := b.s.rpc(context.Background(), a.id.NodeID, path, Command{Node: a.id.NodeID, Operation: "status"}, &out)
		if err == nil || !strings.Contains(err.Error(), "has signed before") {
			t.Fatalf("unsigned answer to %s after A signed: %v", path, err)
		}
	}
	// One entry for the unsigned request that was taken before B signed, and
	// one for the flood of refused requests after; both by the server itself.
	want := []string{audit.ControlUnsigned + "|" + audit.Server + "|" + b.id.Fingerprint + "|", audit.ControlRefused + "|" + audit.Server + "|" + b.id.Fingerprint + "|unsigned request"}
	if len(record) != 2 || record[0] != want[0] || record[1] != want[1] {
		t.Fatalf("activity record: %q", record)
	}
}

// A server on 0.9.15 or older does not sign. What it could ask before, it
// can still ask, except to hand this server a placement or a workload; and
// this server takes its unsigned answers only where they decide nothing
// about a move.
func TestRuleForServersThatDoNotSign(t *testing.T) {
	a, b := twoPaired(t)
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	profiles, err := os.ReadFile(filepath.Join(a.s.Config.StateDir, "profiles.json"))
	must(t, err)
	for path := range signedOnly {
		code, body, _ := deliver(a, b.id.NodeID, path, []byte(`{}`), "")
		if code != http.StatusForbidden || !strings.Contains(body, "only from a server that signs") {
			t.Fatalf("unsigned %s: %d %s", path, code, body)
		}
	}
	for _, path := range []string{"preflight", "plan-placement", "verify-activation", "placement-proof"} {
		if code, body, _ := deliver(a, b.id.NodeID, path, []byte(`{}`), ""); code == http.StatusForbidden {
			t.Fatalf("unsigned %s from a server that never signed was refused for its signature: %s", path, body)
		}
	}
	if code, body, head := deliver(a, b.id.NodeID, "command", statusOf(a.id.NodeID), ""); code != 200 || head.Get(AnswerHeader) != "" {
		t.Fatalf("unsigned status: %d %s (answer signed: %v)", code, body, head.Get(AnswerHeader) != "")
	}
	after, err := os.ReadFile(filepath.Join(a.s.Config.StateDir, "profiles.json"))
	must(t, err)
	if !bytes.Equal(profiles, after) || len(signersOf(t, a)) != 0 {
		t.Fatal("an unsigned request changed the profiles or the record of signers")
	}

	// The other direction: A asks, and a relay answers without a signature,
	// as a 0.9.15 server would.
	var asked []string
	a.s.clientFor = relayed(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, strings.TrimPrefix(r.URL.Path, "/v1/control/"))
		if r.Header.Get(SignatureHeader) == "" {
			t.Error("a request left this server unsigned")
		}
		return answer(true), nil
	})
	for _, path := range []string{"preflight", "plan-placement", "prepare", "commit", "verify-activation", "placement", "compose-placement", "placement-proof"} {
		var out any
		err := a.s.rpc(context.Background(), b.id.NodeID, path, struct{}{}, &out)
		if err == nil || !strings.Contains(err.Error(), "does not sign its control messages") {
			t.Fatalf("an unsigned answer to %s was taken: %v", path, err)
		}
	}
	for _, path := range []string{"command", "disconnect"} {
		var out bool
		if err := a.s.rpc(context.Background(), b.id.NodeID, path, struct{}{}, &out); err != nil || !out {
			t.Fatalf("an unsigned answer to %s from a server that never signed: %v", path, err)
		}
	}
	if len(asked) != 10 || len(signersOf(t, a)) != 0 {
		t.Fatalf("%v %v", asked, signersOf(t, a))
	}
}

// A signature covers the sender, the recipient, the path and the body. A
// genuine request changed in any of them, or handed to another server, is
// refused. Sent again unchanged it is a retransmission, which every control
// request already had to bear.
func TestSignedRequestCannotBeChangedOrRedirected(t *testing.T) {
	a, b := twoPaired(t)
	c := newPeer(t, 3)
	pair(t, c, b)
	pair(t, b, c)
	pair(t, a, c)
	routePeer(b, a) // pairing with C pointed B's requests at C
	seen := tapped(t, b, nil)
	var status map[string]any
	must(t, b.s.rpc(context.Background(), a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "status"}, &status))
	if len(*seen) != 1 || (*seen)[0].signature == "" || (*seen)[0].answerSig == "" {
		t.Fatalf("%+v", *seen)
	}
	x := (*seen)[0]
	if code, body, head := deliver(a, b.id.NodeID, "command", x.body, x.signature); code != 200 || head.Get(AnswerHeader) == "" {
		t.Fatalf("the same request again: %d %s", code, body)
	}
	other := statusOf(a.id.NodeID)
	other = append(other[:len(other)-1], []byte(`,"name":"x"}`)...)
	for name, try := range map[string]func() (int, string, http.Header){
		"another body":      func() (int, string, http.Header) { return deliver(a, b.id.NodeID, "command", other, x.signature) },
		"another path":      func() (int, string, http.Header) { return deliver(a, b.id.NodeID, "disconnect", x.body, x.signature) },
		"another sender":    func() (int, string, http.Header) { return deliver(a, c.id.NodeID, "command", x.body, x.signature) },
		"another recipient": func() (int, string, http.Header) { return deliver(c, b.id.NodeID, "command", x.body, x.signature) },
		"a cut signature": func() (int, string, http.Header) {
			return deliver(a, b.id.NodeID, "command", x.body, x.signature[:len(x.signature)-2])
		},
		"an answer's signature": func() (int, string, http.Header) {
			return deliver(a, b.id.NodeID, "command", x.body, x.answerSig)
		},
	} {
		if code, body, head := try(); code != http.StatusForbidden || head.Get(AnswerHeader) != "" {
			t.Fatalf("%s: %d %s", name, code, body)
		}
	}
	// A request signed with another enrolled server's key, in B's name.
	_, key, err := identity.Signer(c.s.Config.StateDir)
	must(t, err)
	nonce := b64(make([]byte, 16))
	forged := "v1;k=" + b64(c.id.PublicKey) + ";n=" + nonce + ";s=" + b64(ed25519.Sign(key, requestText(b.id.NodeID, a.id.NodeID, "POST", "command", nonce, x.body)))
	if code, body, _ := deliver(a, b.id.NodeID, "command", x.body, forged); code != http.StatusForbidden {
		t.Fatalf("another server's key in B's name: %d %s", code, body)
	}
	// And with a key nobody enrolled.
	pub, priv, _ := ed25519.GenerateKey(nil)
	forged = "v1;k=" + b64(pub) + ";n=" + nonce + ";s=" + b64(ed25519.Sign(priv, requestText(b.id.NodeID, a.id.NodeID, "POST", "command", nonce, x.body)))
	if code, body, _ := deliver(a, b.id.NodeID, "command", x.body, forged); code != http.StatusForbidden {
		t.Fatalf("an unknown key in B's name: %d %s", code, body)
	}
}

// An answer is bound to the one request it answers. A relay cannot change
// it, strip its signature, or play back an answer to an earlier request.
func TestSignedAnswerCannotBeChangedOrPlayedBack(t *testing.T) {
	a, b := twoPaired(t)
	var mode string
	var earlier exchange
	seen := tapped(t, b, func(x *exchange) {
		switch mode {
		case "body":
			x.answer = bytes.Replace(x.answer, []byte(`"maintenance":false`), []byte(`"maintenance":true`), 1)
		case "status":
			x.status = 200
		case "strip":
			x.answerSig = ""
		case "replay":
			x.answer, x.answerSig = earlier.answer, earlier.answerSig
		}
	})
	ask := func(q Command) (map[string]any, error) {
		var out map[string]any
		err := b.s.rpc(context.Background(), a.id.NodeID, "command", q, &out)
		return out, err
	}
	status := Command{Node: a.id.NodeID, Operation: "status"}
	out, err := ask(status)
	must(t, err)
	if out["maintenance"] != false {
		t.Fatalf("%v", out)
	}
	earlier = (*seen)[0]
	for _, mode = range []string{"body", "strip", "replay"} {
		if out, err := ask(status); err == nil {
			t.Fatalf("%s: the changed answer was taken: %v", mode, out)
		}
	}
	// A refusal turned into "200" with the refusal's body.
	mode = "status"
	if out, err := ask(Command{Node: a.id.NodeID, Operation: "no such operation"}); err == nil {
		t.Fatalf("a refusal was turned into an answer: %v", out)
	}
	mode = ""
	if _, err := ask(status); err != nil {
		t.Fatalf("an untouched answer after the attempts: %v", err)
	}
}

// After a real move, the relay answers "running" to the check that guards
// the removal of the retained copy. Without the destination's signature the
// answer is worth nothing and the copy stays.
func TestRetainedCopyIsNotRemovedOnAnUnsignedAnswer(t *testing.T) {
	a, b := twoPaired(t)
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	fixture(t, b, a, workload)
	for _, n := range []testPeer{a, b} {
		must(t, os.Mkdir(n.s.ledger().Dir, 0700))
	}
	must(t, a.s.ledger().Adopt(workload))
	archive := []byte("offline fixture")
	a.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		if op == "export" {
			return os.WriteFile(filepath.Join(r.dir.Path(), stageKey(g)+".archive"), archive, 0600)
		}
		return nil
	}
	b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		if op == "target-check" {
			*out.(*migration.Target) = fixtureTarget
		}
		return nil
	}
	seen := tapped(t, a, nil)
	must(t, a.s.move(context.Background(), workload, b.id.NodeID, uuid.NewString(), func(int, string) error { return nil }))
	for _, x := range *seen {
		if x.signature == "" || x.answerSig == "" {
			t.Fatalf("%s went unsigned during an honest move", x.path)
		}
	}
	phase, grant, err := a.s.ledger().Observation(workload)
	must(t, err)
	if phase != "transferred" || !b.s.ledger().MayStart(workload) || a.s.ledger().MayStart(workload) {
		t.Fatalf("the honest move did not finish: %s", phase)
	}
	stage := filepath.Join(a.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers")
	retained := filepath.Join(stage, stageKey(grant)+".data")
	must(t, os.Mkdir(retained, 0700))

	a.s.clientFor = relayed(func(*http.Request) (*http.Response, error) { return answer(true), nil })
	err = a.s.removeRetained(context.Background(), Command{Operation: "remove-retained", Workload: workload, Transaction: grant.Transaction})
	if err == nil {
		t.Fatal("the retained copy was removed on an unsigned answer")
	}
	if _, e := os.Lstat(retained); e != nil {
		t.Fatalf("the retained copy is gone: %v", e)
	}
	if _, e := os.Lstat(filepath.Join(stage, stageKey(grant)+".archive")); e != nil {
		t.Fatalf("the retained archive is gone: %v", e)
	}
	if now, _, _ := a.s.ledger().Observation(workload); now != "transferred" {
		t.Fatalf("phase %s", now)
	}
}

// The registry is the root process's own file, but with pairing unlocked the
// network process can ask for changes to it. Once a server has signed, its
// node ID stays tied to the key it signed with: the same node ID under
// another key is refused, signed or not.
func TestNodeIDStaysTiedToTheKeyThatSigned(t *testing.T) {
	a, b := twoPaired(t)
	c := newPeer(t, 3)
	var status map[string]any
	must(t, b.s.rpc(context.Background(), a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "status"}, &status))
	path := filepath.Join(a.s.Config.StateDir, "peers.json")
	raw, err := os.ReadFile(path)
	must(t, err)
	if !bytes.Contains(raw, []byte(b.id.Fingerprint)) {
		t.Fatal("the test's view of the registry is wrong")
	}
	must(t, os.WriteFile(path, bytes.ReplaceAll(raw, []byte(b.id.Fingerprint), []byte(c.id.Fingerprint)), 0600))
	_, key, err := identity.Signer(c.s.Config.StateDir)
	must(t, err)
	body := statusOf(a.id.NodeID)
	nonce := b64(make([]byte, 16))
	forged := "v1;k=" + b64(c.id.PublicKey) + ";n=" + nonce + ";s=" + b64(ed25519.Sign(key, requestText(b.id.NodeID, a.id.NodeID, "POST", "command", nonce, body)))
	if code, text, _ := deliver(a, b.id.NodeID, "command", body, forged); code != http.StatusForbidden {
		t.Fatalf("B's node ID under another key, signed with that key: %d %s", code, text)
	}
	if code, text, _ := deliver(a, b.id.NodeID, "command", body, ""); code != http.StatusForbidden {
		t.Fatalf("B's node ID under another key, unsigned: %d %s", code, text)
	}
	if got := signersOf(t, a); got[b.id.NodeID] != b.id.Fingerprint {
		t.Fatalf("the record of signers changed: %v", got)
	}
}

// A record of signers that cannot be read refuses; it is never read as
// "nobody has signed".
func TestDamagedSignerRecordRefuses(t *testing.T) {
	a, b := twoPaired(t)
	must(t, os.WriteFile(filepath.Join(a.s.Config.StateDir, SignersFile), []byte("{"), 0600))
	if code, body, _ := deliver(a, b.id.NodeID, "command", statusOf(a.id.NodeID), ""); code != http.StatusForbidden || !strings.Contains(body, "damaged") {
		t.Fatalf("unsigned request with a damaged record: %d %s", code, body)
	}
	var out map[string]any
	if err := b.s.rpc(context.Background(), a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "status"}, &out); err == nil {
		t.Fatal("a signed request was handled although the signer could not be recorded")
	}
}

// Every genuine signed request of a move A to B is kept by the relay and,
// after the workload has moved back to A, handed to both servers again. The
// signatures are real; the authority records refuse them, and who may start
// the workload does not change.
func TestGenuineMoveRequestsPlayedBackLater(t *testing.T) {
	a, b := twoPaired(t)
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	fixture(t, b, a, workload)
	for _, n := range []testPeer{a, b} {
		must(t, os.Mkdir(n.s.ledger().Dir, 0700))
	}
	must(t, a.s.ledger().Adopt(workload))
	runs := map[string]int{}
	native := func(name string) func(runtimeAdapter, string, migration.Grant, any) error {
		return func(r runtimeAdapter, op string, g migration.Grant, out any) error {
			switch op {
			case "export":
				return os.WriteFile(filepath.Join(r.dir.Path(), stageKey(g)+".archive"), []byte("offline fixture"), 0600)
			case "target-check":
				*out.(*migration.Target) = fixtureTarget
			case "activate":
				runs[name]++
			}
			return nil
		}
	}
	a.s.native, b.s.native = native("a"), native("b")
	out := tapped(t, a, nil)
	must(t, a.s.move(context.Background(), workload, b.id.NodeID, uuid.NewString(), func(int, string) error { return nil }))
	must(t, b.s.move(context.Background(), workload, a.id.NodeID, uuid.NewString(), func(int, string) error { return nil }))
	if !a.s.ledger().MayStart(workload) || b.s.ledger().MayStart(workload) || runs["a"] != 1 || runs["b"] != 1 {
		t.Fatalf("the two honest moves did not end with A as owner: %v", runs)
	}
	_, epochA, grantA, err := a.s.ledger().Status(workload)
	must(t, err)
	_, epochB, grantB, err := b.s.ledger().Status(workload)
	must(t, err)
	var played int
	for _, x := range *out {
		if x.path != "prepare" && x.path != "commit" && x.path != "preflight" {
			continue
		}
		played++
		// To B, whom it was written for: the signature is good, the record refuses.
		if code, body, _ := deliver(b, a.id.NodeID, x.path, x.body, x.signature); code == 200 && strings.TrimSpace(body) == "true" {
			t.Fatalf("an old %s was taken again by the destination", x.path)
		}
		// To A, in B's name: it was never written for A.
		if code, _, _ := deliver(a, b.id.NodeID, x.path, x.body, x.signature); code != http.StatusForbidden {
			t.Fatalf("an old %s for B was taken by A: %d", x.path, code)
		}
	}
	if played < 3 {
		t.Fatalf("the relay saw only %d move requests", played)
	}
	if !a.s.ledger().MayStart(workload) || b.s.ledger().MayStart(workload) || runs["a"] != 1 || runs["b"] != 1 {
		t.Fatalf("played-back requests changed who may start or started something: %v", runs)
	}
	if _, e, g, _ := a.s.ledger().Status(workload); e != epochA || g != grantA {
		t.Fatal("A's authority record changed")
	}
	if _, e, g, _ := b.s.ledger().Status(workload); e != epochB || g != grantB {
		t.Fatal("B's authority record changed")
	}
}

// The method is part of what is signed.
func TestSignedRequestIsTiedToItsMethod(t *testing.T) {
	a, b := twoPaired(t)
	seen := tapped(t, b, nil)
	var status map[string]any
	must(t, b.s.rpc(context.Background(), a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "status"}, &status))
	x := (*seen)[0]
	for _, method := range []string{"GET", "PUT", "HEAD"} {
		r := httptest.NewRequest(method, "/v1/control/command", bytes.NewReader(x.body))
		r.Header.Set(SignatureHeader, x.signature)
		w := httptest.NewRecorder()
		a.s.Peer(b.id.NodeID, w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("a signed POST sent as %s: %d", method, w.Code)
		}
	}
}

// When this server cannot sign (its key cannot be read), it sends no answer
// at all in place of a signed one: an unsigned answer could pass for a real
// one with a server that does not yet know this one signs.
func TestNoAnswerInPlaceOfASignedOne(t *testing.T) {
	a, b := twoPaired(t)
	seen := tapped(t, b, nil)
	var status map[string]any
	must(t, b.s.rpc(context.Background(), a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "status"}, &status))
	x := (*seen)[0]
	key := filepath.Join(a.s.Config.StateDir, identity.KeyFile)
	must(t, os.Rename(key, key+".away"))
	code, body, head := deliver(a, b.id.NodeID, "command", x.body, x.signature)
	must(t, os.Rename(key+".away", key))
	if code != http.StatusServiceUnavailable || body != "" || head.Get(AnswerHeader) != "" {
		t.Fatalf("answer without a key: %d %q", code, body)
	}
}

// The link is removed by a signed request, and the signed answer still
// reaches the asking server although the listener is reloaded right after.
func TestSignedDisconnectIsAnsweredBeforeTheReload(t *testing.T) {
	a, b := twoPaired(t)
	reloaded := 0
	a.s.ReloadPeers = func() { reloaded++ }
	var removed bool
	must(t, b.s.rpc(context.Background(), a.id.NodeID, "disconnect", struct{}{}, &removed))
	if !removed || reloaded != 1 {
		t.Fatalf("removed %v, reloads %d", removed, reloaded)
	}
	if got := signersOf(t, b); got[a.id.NodeID] != a.id.Fingerprint {
		t.Fatalf("the answer's signature was not verified: %v", got)
	}
}
