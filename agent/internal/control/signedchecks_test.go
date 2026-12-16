package control

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/google/uuid"
)

// The checks a root process makes before it believes a control message in a
// paired server's name, beyond the signature itself: the form of what was
// signed, and its own record of which servers sign.

// signWithNonce signs a request the way from's root process does, for any
// path, nonce and body the test chooses.
func signWithNonce(t *testing.T, from, to testPeer, path, nonce string, body []byte) string {
	t.Helper()
	_, key, err := identity.Signer(from.s.Config.StateDir)
	must(t, err)
	return "v1;k=" + b64(from.id.PublicKey) + ";n=" + nonce + ";s=" + b64(ed25519.Sign(key, requestText(from.id.NodeID, to.id.NodeID, "POST", path, nonce, body)))
}

// deliverTo is deliver with the request's target as the network process
// would pass it, escaped characters included.
func deliverTo(n testPeer, caller, target string, body []byte, sig string) (int, string, http.Header) {
	r := httptest.NewRequest("POST", target, bytes.NewReader(body))
	r.Header.Set(SignatureHeader, sig)
	w := httptest.NewRecorder()
	n.s.Peer(caller, w, r)
	return w.Code, strings.TrimSpace(w.Body.String()), w.Header()
}

// A request correctly signed with the sender's own key is still refused when
// what was signed is not of the fixed form, and nothing about the sender is
// recorded.
func TestSignedRequestOfTheWrongFormIsRefused(t *testing.T) {
	nonce, other := b64(bytes.Repeat([]byte{1}, 16)), b64(bytes.Repeat([]byte{2}, 16))
	for name, tc := range map[string]struct {
		target string // as received
		path   string // as signed
		body   func(a testPeer) []byte
		header func(sig string) string
	}{
		// Accepted: the control case.
		"well formed": {target: "/v1/control/command", path: "command"},
		// A line break in the path could make the signed lines run into one
		// another.
		"a line break in the path": {target: "/v1/control/command%0Ax", path: "command\nx"},
		"a NUL in the path":        {target: "/v1/control/command%00", path: "command\x00"},
		// The path is bounded like the rest of the signed text.
		"a path over 200 bytes": {target: "/v1/control/" + strings.Repeat("c", 201), path: strings.Repeat("c", 201)},
		// The body is read into memory before it is checked: it is bounded.
		"a body over the limit": {target: "/v1/control/command", path: "command", body: func(testPeer) []byte { return bytes.Repeat([]byte(" "), maxSignedBody+1) }},
		// The nonce the answer is bound to is the one that was signed: a
		// relay cannot swap it for the nonce of an earlier request.
		"another nonce in the header": {target: "/v1/control/command", path: "command", header: func(sig string) string { return strings.Replace(sig, ";n="+nonce+";", ";n="+other+";", 1) }},
		// Only this version of the header is read.
		"another header version": {target: "/v1/control/command", path: "command", header: func(sig string) string { return "v2" + sig[2:] }},
		// Each field is read only under its own name.
		"a field under another name": {target: "/v1/control/command", path: "command", header: func(sig string) string { return strings.Replace(sig, ";k=", ";x=", 1) }},
	} {
		t.Run(name, func(t *testing.T) {
			a, b := twoPaired(t)
			body := statusOf(a.id.NodeID)
			if tc.body != nil {
				body = tc.body(a)
			}
			sig := signWithNonce(t, b, a, tc.path, nonce, body)
			if tc.header != nil {
				sig = tc.header(sig)
			}
			code, text, head := deliverTo(a, b.id.NodeID, tc.target, body, sig)
			if name == "well formed" {
				if code != 200 || head.Get(AnswerHeader) == "" || signersOf(t, a)[b.id.NodeID] != b.id.Fingerprint {
					t.Fatalf("a well-formed signed request: %d %s", code, text)
				}
				return
			}
			if code != http.StatusForbidden || head.Get(AnswerHeader) != "" || len(signersOf(t, a)) != 0 {
				t.Fatalf("taken: %d %s, signers %v", code, text, signersOf(t, a))
			}
		})
	}
}

// A record of signing servers that is not exactly what this root process
// writes is never read as "nobody has signed": an unsigned request is
// refused, and the record is left as it was.
func TestSignerRecordNotOfOurFormRefuses(t *testing.T) {
	pin := strings.Repeat("ab", 32)
	many := map[string]string{}
	for i := 0; i <= maxSigners; i++ {
		many[uuid.NewString()] = pin
	}
	tooMany, _ := json.Marshal(map[string]any{"version": 1, "signers": many})
	for name, tc := range map[string]struct {
		raw  string
		link bool // the record is a symbolic link to a file with raw
	}{
		// Accepted: the control case, an empty record of our form.
		"our form": {raw: `{"version":1,"signers":{}}`},
		// Another version may mean something else; it is not guessed at.
		"another version": {raw: `{"version":2,"signers":{}}`},
		// Every entry must name a node and a whole key fingerprint.
		"not a node ID":     {raw: `{"version":1,"signers":{"x":"` + pin + `"}}`},
		"a short key print": {raw: `{"version":1,"signers":{"` + uuid.NewString() + `":"abcd"}}`},
		// Never more than this server writes.
		"over the limit": {raw: string(tooMany)},
		// The record is the root process's own file, never one it is pointed to.
		"a link": {raw: `{"version":1,"signers":{}}`, link: true},
	} {
		t.Run(name, func(t *testing.T) {
			a, b := twoPaired(t)
			file := filepath.Join(a.s.Config.StateDir, SignersFile)
			if tc.link {
				target := filepath.Join(a.s.Config.StateDir, "elsewhere.json")
				must(t, os.WriteFile(target, []byte(tc.raw), 0600))
				must(t, os.Symlink(target, file))
			} else {
				must(t, os.WriteFile(file, []byte(tc.raw), 0600))
			}
			code, body, _ := deliver(a, b.id.NodeID, "command", statusOf(a.id.NodeID), "")
			if name == "our form" {
				if code != 200 {
					t.Fatalf("an unsigned status request with an empty record: %d %s", code, body)
				}
				return
			}
			if code != http.StatusForbidden {
				t.Fatalf("unsigned request taken: %d %s", code, body)
			}
			st, err := os.Lstat(file)
			must(t, err)
			if tc.link != (st.Mode()&os.ModeSymlink != 0) {
				t.Fatal("the record was replaced")
			}
			if raw, err := os.ReadFile(file); err != nil || string(raw) != tc.raw {
				t.Fatalf("the record changed: %v", err)
			}
		})
	}
}

// A full record of signing servers takes no new one: the signed request is
// refused rather than taken from a server that could not be recorded.
func TestFullSignerRecordTakesNoNewSigner(t *testing.T) {
	for _, held := range []int{maxSigners - 1, maxSigners} {
		t.Run(fmt.Sprint(held), func(t *testing.T) {
			a, b := twoPaired(t)
			saved := map[string]string{}
			for i := 0; i < held; i++ {
				saved[uuid.NewString()] = strings.Repeat("ab", 32)
			}
			raw, _ := json.Marshal(map[string]any{"version": 1, "signers": saved})
			file := filepath.Join(a.s.Config.StateDir, SignersFile)
			must(t, os.WriteFile(file, raw, 0600))
			var out map[string]any
			err := b.s.rpc(context.Background(), a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "status"}, &out)
			got := signersOf(t, a)
			if held < maxSigners {
				// Accepted: the control case, one place left.
				if err != nil || len(got) != maxSigners || got[b.id.NodeID] != b.id.Fingerprint {
					t.Fatalf("with one place left: %v, %d recorded", err, len(got))
				}
				return
			}
			if err == nil {
				t.Fatal("a signed request was taken although its signer could not be recorded")
			}
			if after, _ := os.ReadFile(file); !bytes.Equal(after, raw) {
				t.Fatalf("the full record changed: %d entries", len(got))
			}
		})
	}
}

// An answer signature that cannot be read is refused like a wrong one; it is
// never taken as "no signature" or as a valid one.
func TestAnswerSignatureOfTheWrongFormIsRefused(t *testing.T) {
	for name, change := range map[string]func(string) string{
		// Accepted: the control case.
		"untouched": func(v string) string { return v },
		// A cut signature.
		"cut": func(v string) string { return v[:len(v)-2] },
		// Another version of the header.
		"another version": func(v string) string { return "v2" + v[2:] },
		// A request's header shape (with a nonce) in place of an answer's.
		"a nonce added": func(v string) string {
			return strings.Replace(v, ";s=", ";n="+b64(make([]byte, 16))+";s=", 1)
		},
		// Only the header's first field is read as the key.
		"fields swapped": func(v string) string {
			parts := strings.Split(v, ";")
			return strings.Join([]string{parts[0], parts[2], parts[1]}, ";")
		},
	} {
		t.Run(name, func(t *testing.T) {
			a, b := twoPaired(t)
			tapped(t, b, func(x *exchange) { x.answerSig = change(x.answerSig) })
			var out map[string]any
			err := b.s.rpc(context.Background(), a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "status"}, &out)
			if name == "untouched" {
				if err != nil || signersOf(t, b)[a.id.NodeID] != a.id.Fingerprint {
					t.Fatalf("an untouched signed answer: %v", err)
				}
				return
			}
			if err == nil || out != nil || len(signersOf(t, b)) != 0 {
				t.Fatalf("taken: %v %v, signers %v", err, out, signersOf(t, b))
			}
		})
	}
}

// A record of signing servers that cannot be read also refuses an unsigned
// answer, even to a request a server that never signed may answer unsigned.
func TestDamagedSignerRecordRefusesAnUnsignedAnswer(t *testing.T) {
	a, b := twoPaired(t)
	b.s.clientFor = relayed(func(*http.Request) (*http.Response, error) { return answer(true), nil })
	for name, raw := range map[string]string{"readable": `{"version":1,"signers":{}}`, "damaged": "{"} {
		must(t, os.WriteFile(filepath.Join(b.s.Config.StateDir, SignersFile), []byte(raw), 0600))
		var out bool
		err := b.s.rpc(context.Background(), a.id.NodeID, "command", struct{}{}, &out)
		if name == "readable" {
			// Accepted: the control case, a server that never signed.
			if err != nil || !out {
				t.Fatalf("an unsigned answer with a readable record: %v", err)
			}
			continue
		}
		if err == nil || out {
			t.Fatal("an unsigned answer was taken although the record of signers could not be read")
		}
	}
}
