package federation

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"io"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// See docs/PAIRING.md for the protocol and the reason for each check.
const (
	pairProtocol  = "mos-nodecontrol/pair/1"
	pairLifetime  = 10 * time.Minute
	revealWindow  = 30 * time.Second
	maxPairBody   = 8 << 10
	maxInbound    = 8
	maxOutbound   = maxPeers // Pair all may ask every server on the LAN
	maxEvents     = 16
	requestsPerIP = 5
	// The code both administrators compare has 6 digits, or 10 when either
	// server asks for the long code (D-029).
	shortCode = 6
	longCode  = 10
)

type pairMessage struct {
	Proto      string `json:"proto"`
	Type       string `json:"type"`
	ID         string `json:"id,omitempty"`
	From       *Peer  `json:"from,omitempty"`
	Peer       *Peer  `json:"peer,omitempty"`
	Hostname   string `json:"hostname,omitempty"`
	PublicKey  []byte `json:"public_key,omitempty"`
	To         string `json:"to"`
	Commitment []byte `json:"commitment,omitempty"`
	NonceA     []byte `json:"nonce_a,omitempty"`
	NonceB     []byte `json:"nonce_b,omitempty"`
	Issued     int64  `json:"issued"`
	// CodeDigits is the code length: in a request, what the asking server
	// wants at least; in a challenge, what will be used. Absent in versions
	// up to 0.9.14, which always use 6. It is inside the signed body, so it
	// cannot be removed or changed on the way.
	CodeDigits int `json:"code_digits,omitempty"`
}

// openSigned verifies an envelope with a key the caller already trusts.
func openSigned(raw []byte, key ed25519.PublicKey, v any) error {
	var env signed
	if json.Unmarshal(raw, &env) != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, env.Body, env.Signature) ||
		json.Unmarshal(env.Body, v) != nil {
		return errors.New("invalid signed message")
	}
	return nil
}

func commitment(nonce []byte) []byte {
	h := sha256.New()
	h.Write([]byte("mos-nodecontrol/pair-commit/1"))
	h.Write(nonce)
	return h.Sum(nil)
}

// PairCode is the short code both administrators compare. pinA belongs to
// the server that asked, pinB to the one that approves.
func PairCode(pinA, pinB string, nonceA, nonceB []byte) string {
	h := sha256.New()
	h.Write([]byte("mos-nodecontrol/pair-code/1"))
	h.Write([]byte(pinA))
	h.Write([]byte(pinB))
	h.Write(nonceA)
	h.Write(nonceB)
	n := binary.BigEndian.Uint64(h.Sum(nil)[:8]) % 1000000
	return fmt.Sprintf("%03d %03d", n/1000, n%1000)
}

// PairCodeLong is the 10-digit code. It uses its own label, so a short and a
// long code for the same exchange are unrelated numbers.
func PairCodeLong(pinA, pinB string, nonceA, nonceB []byte) string {
	h := sha256.New()
	h.Write([]byte("mos-nodecontrol/pair-code/2"))
	h.Write([]byte(pinA))
	h.Write([]byte(pinB))
	h.Write(nonceA)
	h.Write(nonceB)
	n := binary.BigEndian.Uint64(h.Sum(nil)[:8]) % 10_000_000_000
	return fmt.Sprintf("%03d %03d %04d", n/10_000_000, n/10_000%1000, n%10_000)
}

func pairCode(digits int, pinA, pinB string, nonceA, nonceB []byte) string {
	if digits == longCode {
		return PairCodeLong(pinA, pinB, nonceA, nonceB)
	}
	return PairCode(pinA, pinB, nonceA, nonceB)
}

// codeNote is the activity detail for a pairing that used the long code.
func codeNote(digits int) string {
	if digits == longCode {
		return "10-digit code"
	}
	return ""
}

// MOS can forward notifications beyond the administration screen. Only
// the two local pairing screens should present names and comparison codes.
const PairNoticeTitle = "MOS NodeControl"
const PairNoticeMessage = "A pairing request is waiting. Open MOS NodeControl on both servers and compare the codes before approving."

// inbound is a request another server made to this one.
type inbound struct {
	Window     int64  `json:"window"`
	ID         string `json:"id"`
	From       Peer   `json:"from"`
	Hostname   string `json:"hostname"`
	Commitment []byte `json:"commitment"`
	NonceA     []byte `json:"nonce_a,omitempty"`
	NonceB     []byte `json:"nonce_b"`
	Created    int64  `json:"created"`
	Expires    int64  `json:"expires"`
	State      string `json:"state"`                 // new (code not fixed yet) | pending | approved
	Digits     int    `json:"code_digits,omitempty"` // 10 for the long code; absent means 6
}

// outbound is a request this server made to another one.
type outbound struct {
	Window      int64  `json:"window"`
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
	Endpoint    string `json:"endpoint"`
	Hostname    string `json:"hostname"`
	NonceA      []byte `json:"nonce_a"`
	NonceB      []byte `json:"nonce_b"`
	Expires     int64  `json:"expires"`
	Digits      int    `json:"code_digits,omitempty"` // 10 for the long code; absent means 6
	unreachable bool
}

type pairFile struct {
	Version  int         `json:"version"`
	Inbound  []*inbound  `json:"inbound"`
	Outbound []*outbound `json:"outbound"`
}

// RequestView is a request waiting for this server's administrator.
type RequestView struct {
	ID          string `json:"id"`
	Hostname    string `json:"hostname"`
	Endpoint    string `json:"endpoint"`
	Fingerprint string `json:"fingerprint"`
	Code        string `json:"code"`
	State       string `json:"state"` // pending | approved | one-sided
	SecondsLeft int64  `json:"seconds_left"`
	CodeDigits  int    `json:"code_digits"`
}

// OutgoingView is a request this server is waiting on.
type OutgoingView struct {
	ID          string `json:"id"`
	Hostname    string `json:"hostname"`
	Endpoint    string `json:"endpoint"`
	Fingerprint string `json:"fingerprint"`
	Code        string `json:"code"`
	State       string `json:"state"` // waiting | unreachable
	SecondsLeft int64  `json:"seconds_left"`
	CodeDigits  int    `json:"code_digits"`
}

// Event is a recent outcome the page shows. Message says what to do next.
type Event struct {
	Time    string `json:"time"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// Pairing runs both sides of the pairing protocol and cluster introductions.
type Pairing struct {
	// Local window completion bookkeeping, protected by mu.
	starting        int
	completedWindow int64
	completedPeer   string
	// AcceptIntroductions lets enrolled peers add other cluster members here.
	AcceptIntroductions bool
	// LongCode asks for the 10-digit code in every pairing with this
	// server, whichever side starts it. Off by default.
	LongCode bool
	// Notify sends a best-effort MOS notification. Reload tells the agent the
	// registry changed. Both may be nil.
	Notify func(title, message string)
	Reload func()
	Log    func(msg string, args ...any)
	Now    func() time.Time
	// PollInterval paces status polls; RetryInterval and Retries pace
	// introductions to servers that are unreachable.
	PollInterval  time.Duration
	RetryInterval time.Duration
	Retries       int

	o *Overview

	mu      sync.Mutex
	failed  atomic.Bool
	loaded  bool
	in      []*inbound
	out     []*outbound
	closed  map[string]string // request ID to its outcome, for the requester's next poll
	order   []string
	events  []Event
	rate    map[netip.Addr][]time.Time
	used    map[string]int64 // commitments already seen, until they expire
	ctx     context.Context
	wg      sync.WaitGroup
	polling bool
	// stopping is set by Wait, under mu, so that no background work is added
	// to wg while Wait is counting it down.
	stopping bool
}

func NewPairing(o *Overview) *Pairing {
	return &Pairing{Log: func(string, ...any) {}, Now: time.Now, PollInterval: 2 * time.Second,
		RetryInterval: 30 * time.Second, Retries: 20, o: o, closed: map[string]string{}, rate: map[netip.Addr][]time.Time{},
		used: map[string]int64{}, ctx: context.Background()}
}

// Start resumes requests saved before a restart. Background work stops when
// ctx ends; Wait returns once it has.
func (p *Pairing) Start(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ctx = ctx
	p.stopping = false
	p.load()
	p.kick()
}

// Wait returns once background work has ended. Work asked for after Wait
// began is not started: a request that arrives during shutdown must not race
// the countdown.
func (p *Pairing) Wait() {
	p.mu.Lock()
	p.stopping = true
	p.mu.Unlock()
	p.wg.Wait()
}

// load reads saved requests once. The caller holds p.mu.
func (p *Pairing) load() {
	if p.loaded {
		return
	}
	p.loaded = true
	raw, err := ReadPairingFile(p.o.dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var f pairFile
	if err != nil || json.Unmarshal(raw, &f) != nil {
		p.storageFailure()
		return
	}
	dropped := false
	for _, r := range f.Inbound {
		if r != nil && id4(r.ID) && pinPattern.MatchString(r.From.Fingerprint) && (r.State == "pending" || r.State == "approved") {
			if r.State == "pending" && p.tooShort(r.Digits) {
				// Saved before the long code was turned on: never shortened.
				p.event("expired", "The pairing request from %s used a 6-digit code, and this server now asks for 10 digits, so it was closed. Choose Pair on either server again.", r.Hostname)
				dropped = true
				continue
			}
			p.in = append(p.in, r)
		}
	}
	for _, r := range f.Outbound {
		if r != nil && id4(r.ID) && pinPattern.MatchString(r.Fingerprint) && LANEndpoint(r.Endpoint) == nil {
			p.out = append(p.out, r)
		}
	}
	if dropped {
		p.save()
	}
}

// tooShort reports whether a request with this code length may not go on
// here: with the long code on, only 10 digits are accepted (D-029).
func (p *Pairing) tooShort(digits int) bool { return p.LongCode && digits != longCode }

func id4(s string) bool {
	u, err := uuid.Parse(s)
	return err == nil && u.Version() == 4 && u.String() == s
}

// save writes the waiting requests. The caller holds p.mu.
func (p *Pairing) save() error {
	f := pairFile{Version: 1, Inbound: []*inbound{}, Outbound: p.out}
	for _, r := range p.in {
		if r.State != "new" {
			f.Inbound = append(f.Inbound, r)
		}
	}
	if f.Outbound == nil {
		f.Outbound = []*outbound{}
	}
	content, err := json.Marshal(f)
	if err != nil {
		return p.storageFailure()
	}
	content = append(content, '\n')
	if !ValidPairingState(content) {
		return p.storageFailure()
	}
	if p.o.Saved != nil {
		err = p.o.Saved(PairingFile, content)
	} else {
		err = writePairingState(p.o.dir, content)
	}
	if err != nil {
		return p.storageFailure()
	}
	p.closeWhenFinished()
	return nil
}

// event records an outcome for the page. The caller holds p.mu.
func (p *Pairing) event(kind, format string, args ...any) {
	p.events = append(p.events, Event{p.Now().UTC().Format(time.RFC3339), kind, fmt.Sprintf(format, args...)})
	if len(p.events) > maxEvents {
		p.events = p.events[len(p.events)-maxEvents:]
	}
}

// close remembers how a request ended so its requester learns it. The caller holds p.mu.
func (p *Pairing) close(id, outcome string) {
	p.closed[id] = outcome
	p.order = append(p.order, id)
	if len(p.order) > 4*maxInbound {
		delete(p.closed, p.order[0])
		p.order = p.order[1:]
	}
}

// expire drops requests that ran out of time. The caller holds p.mu.
func (p *Pairing) expire() {
	now := p.Now()
	changed := false
	peers, _ := Peers(p.o.dir)
	keep := p.in[:0]
	var window int64
	if len(p.in) > 0 {
		window = p.window()
	}
	for _, r := range p.in {
		peer, linked := peers[r.From.Fingerprint]
		switch {
		case r.State == "approved" && peers != nil && (!linked || peer.NodeID != r.From.NodeID):
			p.close(r.ID, "gone")
			changed = true
		case r.State == "approved" && now.Unix() >= r.Expires && len(r.NonceA) > 0:
			// Keep the one-sided warning without retaining the code inputs.
			r.NonceA, r.NonceB, r.Commitment = nil, nil, nil
			keep = append(keep, r)
			changed = true
		case r.State != "approved" && (window == 0 || window != r.Window):
			p.close(r.ID, "locked")
			changed = true
		case r.State == "pending" && linked:
			// Linked another way meanwhile (an introduction, or a request in
			// the other direction): nothing is left to approve.
			p.close(r.ID, "linked")
			p.event("linked", "%s is already linked with this server, so its pairing request was closed.", r.Hostname)
			changed = true
		case r.State == "new" && now.Sub(time.Unix(r.Created, 0)) >= revealWindow:
			changed = true
		case r.State == "pending" && now.Unix() >= r.Expires:
			p.close(r.ID, "expired")
			p.event("expired", "The pairing request from %s expired. To pair, choose Pair on either server again.", r.Hostname)
			changed = true
		default:
			keep = append(keep, r)
		}
	}
	p.in = keep
	for hash, until := range p.used {
		if now.Unix() >= until {
			delete(p.used, hash)
		}
	}
	if changed {
		p.save()
	}
}

func pairFail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func pairReply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (p *Pairing) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/pair/hello", func(w http.ResponseWriter, r *http.Request) {
		packet, err := p.o.Announcement(p.Now())
		if errors.Is(err, errLocked) || p.Locked() {
			pairFail(w, http.StatusForbidden, "locked")
			return
		}
		if _, _, _, e := peerKey(r.TLS); e != nil || err != nil {
			pairFail(w, http.StatusServiceUnavailable, "not-ready")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(packet)
	})
	mux.HandleFunc("POST /v1/pair/request", p.handleRequest)
	mux.HandleFunc("POST /v1/pair/reveal/{id}", p.handleReveal)
	mux.HandleFunc("GET /v1/pair/status/{id}", p.handleStatus)
	mux.HandleFunc("POST /v1/pair/cancel/{id}", p.handleCancel)
}

// allow applies the per-address request limit. The caller holds p.mu.
func (p *Pairing) allow(src netip.Addr) bool {
	now := p.Now()
	for addr, times := range p.rate {
		for len(times) > 0 && now.Sub(times[0]) >= time.Minute {
			times = times[1:]
		}
		if len(times) == 0 {
			delete(p.rate, addr)
		} else {
			p.rate[addr] = times
		}
	}
	if len(p.rate[src]) >= requestsPerIP || (len(p.rate) >= 256 && p.rate[src] == nil) {
		return false
	}
	p.rate[src] = append(p.rate[src], now)
	return true
}

func (p *Pairing) handleRequest(w http.ResponseWriter, r *http.Request) {
	pin, key, name, err := peerKey(r.TLS)
	src, srcErr := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || srcErr != nil {
		pairFail(w, http.StatusBadRequest, "rejected")
		return
	}
	p.mu.Lock()
	allowed := p.allow(src.Addr().Unmap())
	p.mu.Unlock()
	if !allowed {
		pairFail(w, http.StatusTooManyRequests, "busy")
		return
	}
	window := p.window()
	if window == 0 {
		pairFail(w, http.StatusForbidden, "locked")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPairBody))
	var m pairMessage
	if err != nil || openSigned(raw, key, &m) != nil {
		pairFail(w, http.StatusBadRequest, "rejected")
		return
	}
	self, err := p.o.keys().Signing()
	if err != nil || LANEndpoint(p.o.Address()) != nil {
		pairFail(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	var from netip.AddrPort
	if m.From != nil {
		from, _ = netip.ParseAddrPort(m.From.Endpoint)
	}
	if m.Proto != pairProtocol || m.Type != "request" || m.From == nil || m.To != self.Fingerprint ||
		!bytes.Equal(m.PublicKey, key) || m.From.Fingerprint != pin || m.From.NodeID != name || !nodePattern.MatchString(name) ||
		pin == self.Fingerprint || name == self.NodeID || LANEndpoint(m.From.Endpoint) != nil || from.Addr() != src.Addr().Unmap() ||
		len(m.Commitment) != sha256.Size || !cleanHostname(m.Hostname) || (m.CodeDigits != 0 && m.CodeDigits != shortCode && m.CodeDigits != longCode) {
		pairFail(w, http.StatusBadRequest, "rejected")
		return
	}
	// The longer of what the two servers ask for is used. A request without
	// the field comes from a version that only knows the short code: when
	// this server asks for the long one, it is refused, never shortened.
	digits := max(m.CodeDigits, shortCode)
	if p.LongCode {
		if m.CodeDigits == 0 {
			pairFail(w, http.StatusConflict, "long-code")
			return
		}
		digits = longCode
	}
	now := p.Now()
	if skew := now.Sub(time.Unix(m.Issued, 0)); skew > clockWindow || skew < -clockWindow {
		pairFail(w, http.StatusBadRequest, "clock")
		return
	}
	peers, err := Peers(p.o.dir)
	if err != nil {
		pairFail(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	for _, peer := range peers {
		if peer.Fingerprint == pin || peer.NodeID == name {
			pairFail(w, http.StatusConflict, "already-paired")
			return
		}
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		pairFail(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	rec := &inbound{Window: window, ID: uuid.NewString(), From: Peer{NodeID: name, Fingerprint: pin, Endpoint: m.From.Endpoint}, Hostname: m.Hostname,
		Commitment: m.Commitment, NonceB: nonce, Created: now.Unix(), Expires: now.Add(pairLifetime).Unix(), State: "new"}
	if digits == longCode {
		rec.Digits = longCode
	}
	reply, err := sealWith(p.o.keys(), pairMessage{Proto: pairProtocol, Type: "challenge", ID: rec.ID, NonceB: nonce, To: pin,
		Hostname: displayHostname(p.o.report().Hostname), Issued: now.Unix(), CodeDigits: digits})
	if err != nil {
		pairFail(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	hash := hex.EncodeToString(m.Commitment)
	p.mu.Lock()
	p.load()
	p.expire()
	if rec.Expires, err = p.boundExpiry(rec.Expires, window); err != nil {
		p.mu.Unlock()
		pairFail(w, http.StatusForbidden, "locked")
		return
	}
	if _, replay := p.used[hash]; replay {
		p.mu.Unlock()
		pairFail(w, http.StatusBadRequest, "rejected")
		return
	}
	// A new request from the same key replaces its earlier one.
	keep, waiting := p.in[:0], 0
	replaced := false
	for _, old := range p.in {
		if old.From.Fingerprint == pin && old.State != "approved" {
			replaced = replaced || old.State == "pending"
			p.close(old.ID, "replaced")
			continue
		}
		if old.State != "approved" {
			waiting++
		}
		keep = append(keep, old)
	}
	p.in = keep
	// A challenge is memory-only. Only the removal of an earlier
	// confirmed request needs to reach disk before the reveal.
	if replaced && p.save() != nil {
		p.mu.Unlock()
		pairFail(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	if waiting >= maxInbound || len(p.used) >= 8*maxInbound {
		p.mu.Unlock()
		pairFail(w, http.StatusTooManyRequests, "busy")
		return
	}
	// Remember the commitment for as long as its signed request could be replayed.
	p.used[hash] = now.Add(pairLifetime + 2*clockWindow).Unix()
	p.in = append(p.in, rec)
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(reply)
}

// mine finds the caller's own request. The caller holds p.mu.
func (p *Pairing) mine(r *http.Request) *inbound {
	pin, _, _, err := peerKey(r.TLS)
	if err != nil {
		return nil
	}
	for _, rec := range p.in {
		if rec.ID == r.PathValue("id") && rec.From.Fingerprint == pin {
			return rec
		}
	}
	return nil
}

func (p *Pairing) drop(rec *inbound) {
	for i, r := range p.in {
		if r == rec {
			p.in = append(p.in[:i], p.in[i+1:]...)
			return
		}
	}
}

func (p *Pairing) handleReveal(w http.ResponseWriter, r *http.Request) {
	var body struct {
		NonceA []byte `json:"nonce_a"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPairBody))
	if err != nil || json.Unmarshal(raw, &body) != nil {
		pairFail(w, http.StatusBadRequest, "rejected")
		return
	}
	_, err = p.o.keys().Public()
	if err != nil {
		pairFail(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	p.mu.Lock()
	p.load()
	p.expire()
	rec := p.mine(r)
	if rec == nil || rec.State != "new" {
		p.mu.Unlock()
		pairFail(w, http.StatusBadRequest, "rejected")
		return
	}
	if len(body.NonceA) != 32 || subtle.ConstantTimeCompare(commitment(body.NonceA), rec.Commitment) != 1 {
		p.drop(rec)
		p.mu.Unlock()
		pairFail(w, http.StatusBadRequest, "rejected")
		return
	}
	rec.NonceA, rec.State = body.NonceA, "pending"
	if p.save() != nil {
		p.mu.Unlock()
		pairFail(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	p.mu.Unlock()
	p.Log("pairing request received", "node_id", rec.From.NodeID, "fingerprint", rec.From.Fingerprint)
	if p.Notify != nil {
		p.Notify(PairNoticeTitle, PairNoticeMessage)
	}
	pairReply(w, map[string]string{"state": "pending"})
}

func (p *Pairing) handleStatus(w http.ResponseWriter, r *http.Request) {
	pin, _, _, err := peerKey(r.TLS)
	if err != nil {
		pairFail(w, http.StatusBadRequest, "rejected")
		return
	}
	p.mu.Lock()
	p.load()
	p.expire()
	rec := p.mine(r)
	var approved *inbound
	state := "gone"
	switch {
	case rec == nil:
		if outcome, ok := p.closed[r.PathValue("id")]; ok {
			state = outcome
		}
	case rec.State == "approved" && (p.Now().Unix() >= rec.Expires || len(rec.NonceA) != 32):
		state = "expired"
	case rec.State == "approved":
		copied := *rec
		approved, state = &copied, "approved"
	default:
		state = "pending"
	}
	p.mu.Unlock()
	if approved == nil {
		pairReply(w, map[string]string{"state": state})
		return
	}
	peers, err := Peers(p.o.dir)
	if err != nil || peers[pin].NodeID != approved.From.NodeID {
		pairReply(w, map[string]string{"state": "gone"})
		return
	}
	self, err := p.o.keys().Signing()
	if err != nil {
		pairFail(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	packet, err := sealWith(p.o.keys(), pairMessage{Proto: pairProtocol, Type: "approved", ID: approved.ID,
		Peer: &Peer{NodeID: self.NodeID, Fingerprint: self.Fingerprint, Endpoint: p.o.Address()}, PublicKey: self.PublicKey,
		Hostname: displayHostname(p.o.report().Hostname), To: pin, NonceA: approved.NonceA, NonceB: approved.NonceB, Issued: p.Now().Unix()})
	if err != nil {
		pairFail(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	pairReply(w, map[string]any{"state": "approved", "approved": json.RawMessage(packet)})
}

func (p *Pairing) handleCancel(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.load()
	rec := p.mine(r)
	if rec != nil && rec.State != "approved" {
		p.drop(rec)
		p.close(rec.ID, "cancelled")
		if p.save() != nil {
			p.mu.Unlock()
			pairFail(w, http.StatusServiceUnavailable, "not-ready")
			return
		}
		if rec.State == "pending" {
			p.event("cancelled", "%s cancelled its pairing request. Nothing was changed.", rec.Hostname)
		}
	}
	p.mu.Unlock()
	pairReply(w, map[string]string{"state": "cancelled"})
}

// Approve is the receiving administrator's decision to pair. It enrolls the
// requester; the requester enrolls this server on its next poll.
func (p *Pairing) Approve(id string) error {
	if p.Locked() {
		return errLocked
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	p.expire()
	for _, rec := range p.in {
		if rec.ID != id || rec.State != "pending" {
			continue
		}
		if p.tooShort(rec.Digits) {
			p.drop(rec)
			p.save()
			return errors.New("That pairing request used a 6-digit code, and this server asks for 10 digits. Choose Pair on either server again.")
		}
		peer := rec.From
		peer.Added = p.Now().Unix()
		if err := p.o.registry().Add(peer, rec.Window); err != nil {
			if errors.Is(err, errPeerLimit) {
				return errors.New("This server already has 32 paired servers. Remove one, then approve again.")
			}
			return fmt.Errorf("%s could not be added: %w", rec.Hostname, err)
		}
		rec.State = "approved"
		saveErr := p.save()
		p.Log("pairing approved", "node_id", peer.NodeID, "fingerprint", peer.Fingerprint)
		p.o.audit(audit.PairingApproved, audit.Administrator, peer.Fingerprint, codeNote(rec.Digits))
		if p.Reload != nil {
			p.Reload()
		}
		if saveErr != nil {
			return errors.New("The link was added here, but the approval reply could not be saved. Check both servers for a one-sided link before pairing again.")
		}
		return nil
	}
	return errors.New("That pairing request is no longer waiting. Choose Pair on the other server again.")
}

// Decline removes a waiting request without pairing.
func (p *Pairing) Decline(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	p.expire()
	for _, rec := range p.in {
		if rec.ID == id && rec.State == "pending" {
			p.drop(rec)
			p.close(id, "declined")
			if err := p.save(); err != nil {
				return err
			}
			p.event("declined", "You declined the pairing request from %s. Nothing was changed.", rec.Hostname)
			p.o.audit(audit.PairingDeclined, audit.Administrator, rec.From.Fingerprint, "")
			return nil
		}
	}
	return errors.New("That pairing request is no longer waiting.")
}

// seen is called for every request from an enrolled peer. The first one
// after an approval proves the requester finished its side.
func (p *Pairing) seen(peer Peer) {
	p.mu.Lock()
	p.load()
	var done *inbound
	for _, rec := range p.in {
		if rec.State == "approved" && rec.From.Fingerprint == peer.Fingerprint {
			done = rec
			break
		}
	}
	if done != nil {
		p.drop(done)
		p.completedWindow, p.completedPeer = done.Window, peer.Fingerprint
		p.event("paired", "Paired with %s.", done.Hostname)
		p.save()
	}
	p.mu.Unlock()
	if done != nil {
		p.Log("pairing completed", "node_id", peer.NodeID, "fingerprint", peer.Fingerprint)
		p.introduce(peer)
	}
}

func (p *Pairing) pairClient(pin string) (*http.Client, error) {
	c, err := p.o.pairTLS(pin)
	if err != nil {
		return nil, err
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: c, DialContext: p.o.dialer(), DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

// exchange sends one pairing call and returns the status, the body and the
// server's TLS state.
func exchange(ctx context.Context, client *http.Client, method, url string, body []byte) (int, []byte, *tls.ConnectionState, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxPairBody))
	return resp.StatusCode, raw, resp.TLS, err
}

func unreachable(host string) error {
	return fmt.Errorf("Couldn't reach %s on port %d. Check that it runs MOS NodeControl 0.9.9 or later and that nothing blocks TCP port %d between the servers, then choose Pair again.", host, PeerPort, PeerPort)
}

// Request starts pairing with another server: by fingerprint and endpoint
// from the discovery list, or by address alone (the agent then asks that
// server who it is). It returns the request with the code to compare.
func (p *Pairing) Request(ctx context.Context, pin, endpoint, address string) (OutgoingView, error) {
	defer p.startRequests()()
	none := OutgoingView{}
	self, err := p.o.keys().Signing()
	if err != nil {
		return none, errors.New("This server's identity is not ready. Wait until it shows Healthy, then choose Pair again.")
	}
	local := p.o.Address()
	if LANEndpoint(local) != nil {
		return none, errors.New("Choose this server's cluster address first, then choose Pair again.")
	}
	window := p.window()
	if window == 0 {
		return none, errLocked
	}
	host := ""
	if pin == "" {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			a, e := netip.ParseAddr(address)
			if e != nil {
				return none, errors.New("Enter the other server's LAN address, for example 10.0.0.6, then choose Pair.")
			}
			ap = netip.AddrPortFrom(a, PeerPort)
		}
		endpoint = ap.String()
		if LANEndpoint(endpoint) != nil {
			return none, errors.New("Enter a private LAN address, for example 10.0.0.6, then choose Pair.")
		}
		found, err := p.o.hello(ctx, endpoint, "", 3*time.Second)
		if errors.Is(err, errLocked) {
			return none, errors.New("Pairing is locked on the other server. Choose Unlock pairing there first.")
		}
		if err != nil {
			return none, unreachable(ap.Addr().String())
		}
		pin, host = found.Fingerprint, found.Hostname
	} else if p.o.Discovery != nil {
		if found, ok := p.o.Discovery.lookup(pin); ok {
			host = found.Hostname
		}
	}
	target, err := netip.ParseAddrPort(endpoint)
	if err != nil || LANEndpoint(endpoint) != nil || !pinPattern.MatchString(pin) || pin == self.Fingerprint {
		return none, errors.New("That is not another MOS NodeControl server on this LAN. Choose Refresh, then Pair again.")
	}
	if host == "" {
		host = target.Addr().String()
	}
	peers, err := Peers(p.o.dir)
	if err != nil {
		return none, err
	}
	if _, ok := peers[pin]; ok {
		return none, fmt.Errorf("%s is already paired with this server.", host)
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return none, err
	}
	now := p.Now()
	want := shortCode
	if p.LongCode {
		want = longCode
	}
	body, err := sealWith(p.o.keys(), pairMessage{Proto: pairProtocol, Type: "request",
		From: &Peer{NodeID: self.NodeID, Fingerprint: self.Fingerprint, Endpoint: local}, Hostname: displayHostname(p.o.report().Hostname),
		PublicKey: self.PublicKey, To: pin, Commitment: commitment(nonce), Issued: now.Unix(), CodeDigits: want})
	if err != nil {
		return none, err
	}
	client, err := p.pairClient(pin)
	if err != nil {
		return none, err
	}
	base := "https://" + endpoint + "/v1/pair/"
	status, raw, cs, err := exchange(ctx, client, http.MethodPost, base+"request", body)
	if err != nil {
		return none, unreachable(host)
	}
	if status != http.StatusOK {
		var refusal struct{ Error string }
		_ = json.Unmarshal(raw, &refusal)
		switch refusal.Error {
		case "already-paired":
			return none, fmt.Errorf("%s still lists this server as linked. On %s, remove this server under Linked servers, then choose Pair again.", host, host)
		case "locked":
			return none, fmt.Errorf("%s is not accepting new servers: pairing is locked there. Open MOS NodeControl on %s, choose Unlock pairing, then choose Pair again.", host, host)
		case "busy":
			return none, fmt.Errorf("%s has too many pairing requests waiting. Approve or decline them there, wait a minute, then choose Pair again.", host)
		case "clock":
			return none, fmt.Errorf("Clock differs from %s. Set the date and time on both servers, then choose Pair again.", host)
		case "long-code":
			return none, fmt.Errorf("%s asks for the 10-digit pairing code, which this server's version does not have. Update MOS NodeControl on this server, then choose Pair again.", host)
		case "not-ready":
			return none, fmt.Errorf("%s is not ready to pair. Open MOS NodeControl on it and finish its setup, then choose Pair again.", host)
		}
		return none, fmt.Errorf("%s refused the pairing request. Update MOS NodeControl on both servers to the same version, then choose Pair again.", host)
	}
	_, key, _, err := peerKey(cs)
	var challenge pairMessage
	if err != nil || openSigned(raw, key, &challenge) != nil || challenge.Proto != pairProtocol || challenge.Type != "challenge" ||
		challenge.To != self.Fingerprint || len(challenge.NonceB) != 32 || !id4(challenge.ID) {
		return none, fmt.Errorf("%s sent an invalid reply. Update MOS NodeControl on both servers, then choose Pair again.", host)
	}
	if cleanHostname(challenge.Hostname) {
		host = challenge.Hostname
	}
	// The other server answers with the length that will be used. A version
	// up to 0.9.14 says nothing and means 6. If this server asked for the
	// long code and would get the short one, it stops here, before its
	// number is revealed: the other server never shows a request.
	digits := max(challenge.CodeDigits, shortCode)
	if (challenge.CodeDigits != 0 && digits != shortCode && digits != longCode) || digits < want {
		if challenge.CodeDigits == 0 {
			return none, fmt.Errorf("%s runs a version of MOS NodeControl without the 10-digit pairing code that this server asks for. Update MOS NodeControl on %s to a version after 0.9.14, then choose Pair again.", host, host)
		}
		return none, fmt.Errorf("%s sent an invalid reply. Update MOS NodeControl on both servers, then choose Pair again.", host)
	}
	rec := &outbound{Window: window, ID: challenge.ID, Fingerprint: pin, Endpoint: endpoint, Hostname: host, NonceA: nonce, NonceB: challenge.NonceB,
		Expires: now.Add(pairLifetime).Unix()}
	if digits == longCode {
		rec.Digits = longCode
	}
	// Even when the reply is lost the other side may have saved the
	// request. Withdraw it best effort after releasing the local lock.
	recorded := false
	defer func() {
		if !recorded {
			p.withdraw(context.WithoutCancel(ctx), rec)
		}
	}()
	reveal, _ := json.Marshal(map[string][]byte{"nonce_a": nonce})
	status, _, _, err = exchange(ctx, client, http.MethodPost, base+"reveal/"+challenge.ID, reveal)
	if err != nil || status != http.StatusOK {
		return none, unreachable(host)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	if rec.Expires, err = p.boundExpiry(rec.Expires, window); err != nil {
		return none, err
	}
	if slices.ContainsFunc(p.in, func(r *inbound) bool { return r.ID == rec.ID }) ||
		slices.ContainsFunc(p.out, func(r *outbound) bool { return r.ID == rec.ID }) {
		return none, errors.New("That pairing request ID is already in use. Start a fresh request.")
	}
	keep := p.out[:0]
	for _, old := range p.out {
		if old.Fingerprint != pin {
			keep = append(keep, old)
		}
	}
	p.out = keep
	if len(p.out) >= maxOutbound {
		return none, errors.New("Too many pairing requests are waiting. Cancel one, then choose Pair again.")
	}
	p.out = append(p.out, rec)
	if err := p.save(); err != nil {
		return none, err
	}
	recorded = true
	p.kick()
	p.Log("pairing requested", "fingerprint", pin)
	p.o.audit(audit.PairingRequested, audit.Administrator, pin, codeNote(rec.Digits))
	return p.outgoing(rec, self.Fingerprint), nil
}

func (p *Pairing) outgoing(rec *outbound, self string) OutgoingView {
	state := "waiting"
	if rec.unreachable {
		state = "unreachable"
	}
	return OutgoingView{rec.ID, rec.Hostname, rec.Endpoint, rec.Fingerprint, pairCode(rec.Digits, self, rec.Fingerprint, rec.NonceA, rec.NonceB),
		state, max(0, rec.Expires-p.Now().Unix()), max(rec.Digits, shortCode)}
}

// Cancel withdraws a request this server made.
func (p *Pairing) Cancel(ctx context.Context, id string) error {
	p.mu.Lock()
	p.load()
	var rec *outbound
	var err error
	for i, r := range p.out {
		if r.ID == id {
			rec = r
			p.out = append(p.out[:i], p.out[i+1:]...)
			if err = p.save(); err != nil {
				break
			}
			p.event("cancelled", "You cancelled the pairing request to %s. If it was already approved there, remove the one-sided link there.", r.Hostname)
			p.o.audit(audit.PairingCancelled, audit.Administrator, r.Fingerprint, "")
			break
		}
	}
	p.mu.Unlock()
	if rec == nil {
		return errors.New("That pairing request is no longer waiting.")
	}
	p.withdraw(ctx, rec)
	return err
}

func (p *Pairing) withdraw(ctx context.Context, rec *outbound) {
	if client, err := p.pairClient(rec.Fingerprint); err == nil {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, _, _, _ = exchange(ctx, client, http.MethodPost, "https://"+rec.Endpoint+"/v1/pair/cancel/"+rec.ID, nil)
	}
}

// kick starts the poller if requests are waiting. The caller holds p.mu.
func (p *Pairing) kick() {
	if p.polling || p.stopping || len(p.out) == 0 || p.ctx.Err() != nil {
		return
	}
	p.polling = true
	p.wg.Add(1)
	ctx := p.ctx
	go func() {
		defer p.wg.Done()
		for {
			p.mu.Lock()
			waiting := append([]*outbound(nil), p.out...)
			if len(waiting) == 0 || ctx.Err() != nil {
				p.polling = false
				p.mu.Unlock()
				return
			}
			p.mu.Unlock()
			for _, rec := range waiting {
				p.poll(ctx, rec)
			}
			select {
			case <-ctx.Done():
			case <-time.After(p.PollInterval):
			}
		}
	}()
}

// finish removes an outgoing request with its outcome. It reports whether
// the request was still waiting.
func (p *Pairing) finish(rec *outbound, kind, format string, args ...any) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.finishLocked(rec, kind, format, args...)
}

func (p *Pairing) finishLocked(rec *outbound, kind, format string, args ...any) bool {
	for i, r := range p.out {
		if r == rec {
			p.out = append(p.out[:i], p.out[i+1:]...)
			if kind == "paired" {
				p.completedWindow, p.completedPeer = rec.Window, rec.Fingerprint
			}
			if p.save() == nil {
				p.event(kind, format, args...)
			}
			return true
		}
	}
	return false
}

const expiredRequest = "The pairing request to %s expired. If it was already approved there, remove the one-sided link there. Unlock pairing on both servers and choose Pair again."

func (p *Pairing) poll(ctx context.Context, rec *outbound) {
	host := rec.Hostname
	if !p.inWindow(rec.Window) {
		if p.finish(rec, "locked", "Pairing with %s ended when this server closed pairing.", host) {
			p.withdraw(ctx, rec)
		}
		return
	}
	if p.tooShort(rec.Digits) {
		// Saved before the long code was turned on: withdraw it, also on
		// the other server, rather than complete it with 6 digits.
		if client, err := p.pairClient(rec.Fingerprint); err == nil {
			one, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, _, _, _ = exchange(one, client, http.MethodPost, "https://"+rec.Endpoint+"/v1/pair/cancel/"+rec.ID, nil)
			cancel()
		}
		p.finish(rec, "failed", "The pairing request to %s used a 6-digit code, and this server now asks for 10 digits, so it was withdrawn. If %s approved it already, remove this server there. Then choose Pair again.", host, host)
		return
	}
	if p.Now().Unix() >= rec.Expires {
		p.finish(rec, "expired", expiredRequest, host)
		return
	}
	if peers, err := Peers(p.o.dir); err == nil {
		if _, linked := peers[rec.Fingerprint]; linked {
			p.finish(rec, "linked", "%s is now linked with this server through the cluster, so the pairing request to it was closed.", host)
			return
		}
	}
	client, err := p.pairClient(rec.Fingerprint)
	if err != nil {
		return
	}
	one, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	status, raw, cs, err := exchange(one, client, http.MethodGet, "https://"+rec.Endpoint+"/v1/pair/status/"+rec.ID, nil)
	var reply struct {
		State    string
		Approved json.RawMessage
	}
	p.mu.Lock()
	rec.unreachable = err != nil || status != http.StatusOK || json.Unmarshal(raw, &reply) != nil
	failed := rec.unreachable
	p.mu.Unlock()
	if failed {
		return
	}
	switch reply.State {
	case "pending":
	case "approved":
		p.complete(ctx, rec, reply.Approved, cs)
	case "linked":
		// The other server linked with us another way; our registry follows
		// by the same introduction, so there is nothing to report as failed.
		p.finish(rec, "linked", "%s closed the pairing request because the two servers are being linked through the cluster.", host)
	case "locked":
		p.finish(rec, "declined", "%s locked pairing before the request was approved. Nothing was changed. Choose Unlock pairing on %s, then choose Pair again.", host, host)
	case "declined":
		p.finish(rec, "declined", "%s declined the pairing request. Nothing was changed. If that was a mistake, choose Pair again.", host)
	case "expired":
		p.finish(rec, "expired", expiredRequest, host)
	default:
		p.finish(rec, "expired", "%s no longer has the pairing request. Choose Pair again, then approve it on %s within 10 minutes.", host, host)
	}
}

// complete checks the approval and enrolls the server that sent it.
func (p *Pairing) complete(ctx context.Context, rec *outbound, raw []byte, cs *tls.ConnectionState) {
	host := rec.Hostname
	invalid := func() {
		p.finish(rec, "failed", "%s sent an approval that did not match this request, so nothing was changed. Choose Pair again and compare the codes.", host)
	}
	self, err := p.o.keys().Public()
	pin, key, name, keyErr := peerKey(cs)
	var m pairMessage
	if err != nil || keyErr != nil || pin != rec.Fingerprint || openSigned(raw, key, &m) != nil {
		invalid()
		return
	}
	dialled, _ := netip.ParseAddrPort(rec.Endpoint)
	if m.Proto != pairProtocol || m.Type != "approved" || m.ID != rec.ID || m.To != self.Fingerprint || m.Peer == nil ||
		!bytes.Equal(m.PublicKey, key) || !bytes.Equal(m.NonceA, rec.NonceA) || !bytes.Equal(m.NonceB, rec.NonceB) ||
		m.Peer.Fingerprint != pin || m.Peer.NodeID != name || !nodePattern.MatchString(name) || name == self.NodeID ||
		LANEndpoint(m.Peer.Endpoint) != nil {
		invalid()
		return
	}
	if announced, _ := netip.ParseAddrPort(m.Peer.Endpoint); announced.Addr() != dialled.Addr() {
		invalid()
		return
	}
	peer := Peer{NodeID: name, Fingerprint: pin, Endpoint: m.Peer.Endpoint, Added: p.Now().Unix()}
	if !p.commitApproval(rec, peer) {
		return
	}
	p.Log("pairing completed", "node_id", peer.NodeID, "fingerprint", peer.Fingerprint)
	if p.Reload != nil {
		p.Reload()
	}
	p.introduce(peer)
}

// commitApproval serializes admission with cancellation and replacement.
// No peer I/O is done here. The registry checks the same window under its
// own lock, including in the privileged process.
func (p *Pairing) commitApproval(rec *outbound, peer Peer) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !slices.Contains(p.out, rec) {
		return false
	}
	host := rec.Hostname
	if !p.inWindow(rec.Window) {
		p.finishLocked(rec, "failed", "%s approved, but pairing was locked on this server meanwhile, so nothing was added here. Remove this server on %s, choose Unlock pairing here, then choose Pair again.", host, host)
		return false
	}
	if p.Now().Unix() >= rec.Expires {
		p.finishLocked(rec, "expired", expiredRequest, host)
		return false
	}
	err := p.o.registry().Add(peer, rec.Window)
	if errors.Is(err, errEnrolled) {
		// A concurrent enrollment of the same identity may already have succeeded.
		if peers, e := Peers(p.o.dir); e == nil && peers[peer.Fingerprint].NodeID == peer.NodeID {
			err = nil
		}
	}
	if err != nil {
		p.finishLocked(rec, "failed", "%s approved, but this server could not add it: %v. Fix that, remove this server on %s, then choose Pair again.", host, err, host)
		return false
	}
	return p.finishLocked(rec, "paired", "Paired with %s.", host)
}

// View lists what the page shows: requests to approve, requests this server
// is waiting on, and recent outcomes.
func (p *Pairing) View() ([]RequestView, []OutgoingView, []Event) {
	in, out, events, _ := p.view()
	return in, out, events
}

// Use the same window for the comparison codes and the reported lock.
// An outbound worker can still be finishing an expired request. Its
// pending cleanup must never extend the time a comparison is shown.
func (p *Pairing) view() ([]RequestView, []OutgoingView, []Event, int64) {
	in, out := []RequestView{}, []OutgoingView{}
	self, err := p.o.keys().Public()
	if err != nil {
		return in, out, []Event{}, 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	p.expire()
	now := p.Now().Unix()
	window := p.window()
	for _, rec := range p.in {
		state := rec.State
		code := ""
		switch {
		case state == "approved":
			if now >= rec.Expires || len(rec.NonceA) == 0 {
				state = "one-sided"
			}
		case state == "pending" && now < rec.Expires && window != 0 && window == rec.Window:
			code = pairCode(rec.Digits, rec.From.Fingerprint, self.Fingerprint, rec.NonceA, rec.NonceB)
		default:
			continue
		}
		in = append(in, RequestView{rec.ID, rec.Hostname, rec.From.Endpoint, rec.From.Fingerprint,
			code, state, max(0, rec.Expires-now), max(rec.Digits, shortCode)})
	}
	for _, rec := range p.out {
		if window != 0 && window == rec.Window && now < rec.Expires {
			if item := p.outgoing(rec, self.Fingerprint); item.SecondsLeft > 0 {
				out = append(out, item)
			}
		}
	}
	return in, out, append([]Event{}, p.events...), window
}
