package federation

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
)

var (
	shortShape = regexp.MustCompile(`^\d{3} \d{3}$`)
	longShape  = regexp.MustCompile(`^\d{3} \d{3} \d{4}$`)
)

// long turns the 10-digit code on for a node, as "longPairingCode": true does.
func (n *lanNode) long() *lanNode {
	n.view.Pair.LongCode = true
	return n
}

// notesOf collects the activity entries a node writes, as kind:detail.
func notesOf(n *lanNode) func() string {
	var mu sync.Mutex
	var got []string
	n.view.Audit = func(kind, _, _, detail string) {
		mu.Lock()
		got = append(got, kind+":"+detail)
		mu.Unlock()
	}
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(got, " ")
	}
}

func TestLongCodeIsItsOwnNumber(t *testing.T) {
	pinA, pinB := strings.Repeat("a", 64), strings.Repeat("b", 64)
	nonceA, nonceB := make([]byte, 32), make([]byte, 32)
	_, _ = rand.Read(nonceA)
	_, _ = rand.Read(nonceB)
	short, long := PairCode(pinA, pinB, nonceA, nonceB), PairCodeLong(pinA, pinB, nonceA, nonceB)
	if !shortShape.MatchString(short) || !longShape.MatchString(long) {
		t.Fatalf("shapes: %q %q", short, long)
	}
	if long != PairCodeLong(pinA, pinB, nonceA, nonceB) || long == PairCodeLong(pinB, pinA, nonceA, nonceB) {
		t.Fatal("the long code is not a fixed function of both servers in order")
	}
	// The short code is not the start or the end of the long one, except by
	// chance: over many exchanges they must differ nearly always.
	same := 0
	for i := 0; i < 200; i++ {
		_, _ = rand.Read(nonceA)
		s, l := strings.ReplaceAll(PairCode(pinA, pinB, nonceA, nonceB), " ", ""), strings.ReplaceAll(PairCodeLong(pinA, pinB, nonceA, nonceB), " ", "")
		if strings.HasPrefix(l, s) || strings.HasSuffix(l, s) {
			same++
		}
	}
	if same > 2 {
		t.Fatalf("the short code is part of the long one in %d of 200 exchanges", same)
	}
	if pairCode(0, pinA, pinB, nonceA, nonceB) != PairCode(pinA, pinB, nonceA, nonceB) || pairCode(longCode, pinA, pinB, nonceA, nonceB) != PairCodeLong(pinA, pinB, nonceA, nonceB) {
		t.Fatal("pairCode picks the wrong form")
	}
}

// Whichever server asks for the long code, both show the same 10-digit code,
// and the record says so. With the setting off on both, nothing changes.
func TestLongCodeWhenEitherServerAsks(t *testing.T) {
	for name, tc := range map[string]struct{ a, b, long bool }{
		"neither":       {false, false, false},
		"the requester": {true, false, true},
		"the approver":  {false, true, true},
		"both":          {true, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLAN()
			a, b := newLANNode(t, l, "nas-a", 5), newLANNode(t, l, "nas-b", 6)
			a.view.Pair.LongCode, b.view.Pair.LongCode = tc.a, tc.b
			notesA, notesB := notesOf(a), notesOf(b)
			a.start()
			b.start()
			out := a.request(b)
			in := b.waiting()
			shape, digits, note := shortShape, 6, ""
			if tc.long {
				shape, digits, note = longShape, 10, "10-digit code"
			}
			if len(in) != 1 || in[0].Code != out.Code || !shape.MatchString(out.Code) || out.CodeDigits != digits || in[0].CodeDigits != digits {
				t.Fatalf("codes: asked %q (%d), waiting %+v", out.Code, out.CodeDigits, in)
			}
			if got := <-b.notes; got != PairNoticeMessage || strings.Contains(got, out.Code) || strings.Contains(got, "nas-a") {
				t.Fatal("pairing notification must not carry a comparison code or name")
			}
			// A restart keeps the length: the code on the page does not change.
			b.restart()
			b.view.Pair.LongCode = tc.b
			notesB = notesOf(b)
			if again := b.waiting(); len(again) != 1 || again[0].Code != out.Code || again[0].CodeDigits != digits {
				t.Fatalf("after a restart: %+v", again)
			}
			if err := b.view.Pair.Approve(in[0].ID); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the servers to enroll each other", func() bool { return linked(a, b) })
			if got := notesA(); got != "pairing-requested:"+note {
				t.Fatalf("requester recorded %q", got)
			}
			if got := notesB(); got != "pairing-approved:"+note {
				t.Fatalf("approver recorded %q", got)
			}
			if a.view.State("0.9.9").LongCode != tc.a || b.view.State("0.9.9").LongCode != tc.b {
				t.Fatal("the page is not told the setting")
			}
		})
	}
}

// oldRequest sends a request as 0.9.14 does: without the length field.
func oldRequest(t *testing.T, from, to *lanNode, edit func(*pairMessage)) (int, string, pairMessage) {
	t.Helper()
	id, key, err := identity.Signer(from.dir)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, 32)
	_, _ = rand.Read(nonce)
	m := pairMessage{Proto: pairProtocol, Type: "request", From: &Peer{NodeID: id.NodeID, Fingerprint: id.Fingerprint, Endpoint: from.endpoint},
		Hostname: from.name, PublicKey: id.PublicKey, To: to.id.Fingerprint, Commitment: commitment(nonce), Issued: time.Now().Unix()}
	if edit != nil {
		edit(&m)
	}
	body, err := seal(key, m)
	if err != nil {
		t.Fatal(err)
	}
	status, raw := rawCall(t, from, to, http.MethodPost, "/v1/pair/request", body)
	var refusal struct{ Error string }
	_ = json.Unmarshal(raw, &refusal)
	var challenge pairMessage
	if status == http.StatusOK {
		if err := openSigned(raw, to.id.PublicKey, &challenge); err != nil {
			t.Fatal(err)
		}
	}
	return status, refusal.Error, challenge
}

// A server on 0.9.14 asks a server that wants the long code: refused, and
// nothing waits for approval. Without the setting it pairs as it always did.
func TestOlderRequesterAndTheLongCode(t *testing.T) {
	l := newLAN()
	old, strict, plain := newLANNode(t, l, "nas-old", 5).start(), newLANNode(t, l, "nas-b", 6).long().start(), newLANNode(t, l, "nas-c", 7).start()
	status, code, _ := oldRequest(t, old, strict, nil)
	if status != http.StatusConflict || code != "long-code" || len(strict.inbound()) != 0 {
		t.Fatalf("a request without a length was answered %d %q with %d stored", status, code, len(strict.inbound()))
	}
	status, _, challenge := oldRequest(t, old, plain, nil)
	if status != http.StatusOK || challenge.CodeDigits != shortCode {
		t.Fatalf("plain server answered %d with length %d", status, challenge.CodeDigits)
	}
	// A length that is neither 6 nor 10 is not a request this protocol knows.
	for _, digits := range []int{1, 4, 7, 12, -6, 1000} {
		if status, _, _ := oldRequest(t, old, plain, func(m *pairMessage) { m.CodeDigits = digits }); status == http.StatusOK {
			t.Errorf("length %d accepted", digits)
		}
	}
}

// The length is inside the signed request. Someone in the middle who removes
// or lowers it breaks the signature and the request is refused.
func TestLengthCannotBeStrippedOnTheWay(t *testing.T) {
	l := newLAN()
	a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).start()
	id, key, err := identity.Signer(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, 32)
	_, _ = rand.Read(nonce)
	body, err := seal(key, pairMessage{Proto: pairProtocol, Type: "request", From: &Peer{NodeID: id.NodeID, Fingerprint: id.Fingerprint, Endpoint: a.endpoint},
		Hostname: a.name, PublicKey: id.PublicKey, To: b.id.Fingerprint, Commitment: commitment(nonce), Issued: time.Now().Unix(), CodeDigits: longCode})
	if err != nil {
		t.Fatal(err)
	}
	var env signed
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string][2]string{
		"removed": {`,"code_digits":10`, ``},
		"lowered": {`"code_digits":10`, `"code_digits":6`},
	} {
		if !strings.Contains(string(env.Body), change[0]) {
			t.Fatalf("the signed body has no %s", change[0])
		}
		forged, _ := json.Marshal(signed{[]byte(strings.Replace(string(env.Body), change[0], change[1], 1)), env.Signature})
		if status, _ := rawCall(t, a, b, http.MethodPost, "/v1/pair/request", forged); status != http.StatusBadRequest {
			t.Errorf("length %s on the way: answered %d", name, status)
		}
	}
	if len(b.inbound()) != 0 {
		t.Fatal("a tampered request was stored")
	}
	// The untouched request is fine and gets the long code.
	status, raw := rawCall(t, a, b, http.MethodPost, "/v1/pair/request", body)
	var challenge pairMessage
	if status != http.StatusOK || openSigned(raw, b.id.PublicKey, &challenge) != nil || challenge.CodeDigits != longCode {
		t.Fatalf("untouched request: %d, length %d", status, challenge.CodeDigits)
	}
}

// fakeApprover answers pairing requests the way a server would, with the
// given length in its challenge (0: say nothing, as 0.9.14 does). It counts
// how often the requester went on to reveal its number.
func fakeApprover(t *testing.T, l *fakeLAN, n *lanNode, digits int) *int {
	t.Helper()
	_, key, err := identity.Signer(n.dir)
	if err != nil {
		t.Fatal(err)
	}
	reveals := new(int)
	var mu sync.Mutex
	serveFake(t, l, n, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/pair/hello":
			http.NotFound(w, r)
		case r.URL.Path == "/v1/pair/request":
			pin, _, _, _ := peerKey(r.TLS)
			nonce := make([]byte, 32)
			_, _ = rand.Read(nonce)
			reply, _ := seal(key, pairMessage{Proto: pairProtocol, Type: "challenge", ID: "6f1c2c1e-8c0a-4f0e-9d3b-1a2b3c4d5e6f", NonceB: nonce,
				To: pin, Hostname: n.name, Issued: time.Now().Unix(), CodeDigits: digits})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(reply)
		case strings.HasPrefix(r.URL.Path, "/v1/pair/reveal/"):
			mu.Lock()
			*reveals++
			mu.Unlock()
			pairReply(w, map[string]string{"state": "pending"})
		default:
			pairFail(w, http.StatusNotFound, "unknown")
		}
	})
	return reveals
}

// A server that asks for the long code never settles for the short one: an
// older server, or an answer that says 6, ends the attempt before this
// server's number is revealed, with a message that says what to do.
func TestLongCodeIsNeverShortened(t *testing.T) {
	for name, tc := range map[string]struct {
		digits int
		say    string
	}{
		"an older server":   {0, "without the 10-digit pairing code"},
		"an answer of 6":    {shortCode, "invalid reply"},
		"an answer of 7":    {7, "invalid reply"},
		"an answer of 1000": {1000, "invalid reply"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLAN()
			a, b := newLANNode(t, l, "nas-a", 5).long().start(), newLANNode(t, l, "nas-b", 6)
			reveals := fakeApprover(t, l, b, tc.digits)
			_, err := a.view.Pair.Request(bg, b.id.Fingerprint, b.endpoint, "")
			if err == nil || !strings.Contains(err.Error(), tc.say) || !strings.Contains(err.Error(), "nas-b") {
				t.Fatalf("request: %v", err)
			}
			if *reveals != 0 || len(a.outgoing()) != 0 || len(a.peers()) != 0 {
				t.Fatalf("the attempt went on: %d reveals, %d waiting", *reveals, len(a.outgoing()))
			}
		})
	}
	// The same older server pairs fine with a server that does not ask for
	// the long code, and an answer of 10 is taken by a server that asked for 6.
	for digits, shape := range map[int]*regexp.Regexp{0: shortShape, shortCode: shortShape, longCode: longShape} {
		l := newLAN()
		a, b := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6)
		reveals := fakeApprover(t, l, b, digits)
		out, err := a.view.Pair.Request(bg, b.id.Fingerprint, b.endpoint, "")
		if err != nil || *reveals != 1 || !shape.MatchString(out.Code) {
			t.Fatalf("answer %d: %v, code %q, %d reveals", digits, err, out.Code, *reveals)
		}
	}
}

// Pair all decides the length server by server.
func TestPairAllMixesCodeLengths(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5).start(), newLANNode(t, l, "nas-b", 6).long().start(), newLANNode(t, l, "nas-c", 7).start()
	for _, n := range []*lanNode{a, b, c} {
		n.announce()
	}
	eventually(t, "nas-a to hear both", func() bool { return len(a.view.Discovery.List()) == 2 })
	res := a.pairAll()
	if len(res.Requested) != 2 || len(res.Failed) != 0 {
		t.Fatalf("pair all: %+v", res)
	}
	lengths := map[string]int{}
	for _, out := range res.Requested {
		lengths[out.Hostname] = out.CodeDigits
	}
	if lengths["nas-b"] != 10 || lengths["nas-c"] != 6 {
		t.Fatalf("lengths: %v", lengths)
	}
	if in := b.waiting(); len(in) != 1 || !longShape.MatchString(in[0].Code) {
		t.Fatalf("nas-b shows %+v", in)
	}
	if in := c.waiting(); len(in) != 1 || !shortShape.MatchString(in[0].Code) {
		t.Fatalf("nas-c shows %+v", in)
	}
}
