package privsep

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"context"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/storage"
)

// Limits on what the network process may send.
const (
	maxHandshake   = 160
	maxPairingFile = 1 << 20
	maxSmallBody   = 16 << 10
	maxTitle       = 80
	maxMessage     = 400
)

// CallerHeader names the enrolled server on whose behalf the network process
// relays a control request. The main process checks it against its own
// registry; it is never taken from the LAN.
const CallerHeader = "Nodecontrol-Caller"

// Facts is the little the network process needs to know about this server
// to describe it to others. Everything in it is already public to peers.
type Facts struct {
	Hostname      string  `json:"hostname"`
	NodeID        string  `json:"node_id"`
	Status        string  `json:"status"`
	PluginVersion string  `json:"plugin_version"`
	MOSVersion    *string `json:"mos_version"`
	// Alerts: this server sends notices about other servers (package alerts).
	Alerts bool `json:"alerts,omitempty"`
}

// Helper is the main process's side: the closed list of things the network
// process may ask for. Every request is treated as hostile input.
type Helper struct {
	// StateDir holds the real registry, key and state. MirrorDir is the
	// network process's read-only copy; Owner (may be nil) owns its files.
	StateDir  string
	MirrorDir string
	Owner     *Owner
	// AcceptIntroductions mirrors the setting: without it no introduced
	// peer is added, whatever the network process says.
	AcceptIntroductions bool

	Facts   func() Facts
	Node    func(context.Context) (federation.Node, bool)
	Metrics func(res string, since uint64, epoch string, static, series bool) federation.NodeMetrics
	// Control handles a relayed /v1/control/ request for an enrolled caller.
	Control func(actor string, w http.ResponseWriter, r *http.Request)
	Notify  func(title, message string)
	// Activity reads this server's activity record; Audit adds to it.
	Activity func(epoch string, since uint64) audit.Answer
	Audit    func(kind, actor, subject, detail string)
	// Storage reads this server's storage report (package storage).
	Storage func() storage.Answer
	// Assigned lists the private addresses this server has now. With it, a
	// paired server may replace a cluster address it no longer has.
	Assigned func() ([]string, error)
	Now      func() time.Time
	reported limiter
	moved    limiter

	mu sync.Mutex // state changes run one at a time
}

// Owner is the user and group of the network process.
type Owner struct{ UID, GID int }

func (h *Helper) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, code)
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// body reads at most limit bytes; a longer body is refused, not cut.
func body(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		refuse(w, http.StatusRequestEntityTooLarge, "too-large")
		return nil, false
	}
	return raw, true
}

// strict decodes one JSON value with no unknown fields and nothing after it.
func strict(raw []byte, v any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

// Handler returns the helper's routes. Anything else answers 404.
func (h *Helper) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /identity", h.identity)
	m.HandleFunc("GET /facts", func(w http.ResponseWriter, _ *http.Request) { reply(w, h.Facts()) })
	m.HandleFunc("POST /sign/certificate", h.certificate)
	m.HandleFunc("POST /sign/handshake", h.handshake)
	m.HandleFunc("POST /sign/message", h.message)
	m.HandleFunc("GET /node", h.node)
	m.HandleFunc("GET /metrics", h.metrics)
	m.HandleFunc("POST /registry/add", h.registryAdd)
	m.HandleFunc("GET /registry/view", func(w http.ResponseWriter, r *http.Request) {
		a, err := federation.AccessFor(h.StateDir, r.URL.Query().Get("node"))
		if err != nil || a.Fingerprint != r.URL.Query().Get("pin") {
			refuse(w, http.StatusForbidden, "peer authorization failed")
			return
		}
		reply(w, a.Allow.Inventory)
	})
	m.HandleFunc("POST /registry/finish", h.registryFinish)
	m.HandleFunc("POST /registry/remove-introduced", h.registryRemoveIntroduced)
	m.HandleFunc("POST /registry/endpoint", h.registryEndpoint)
	m.HandleFunc("PUT /state/pairing", h.savePairing)
	m.HandleFunc("PUT /state/address", h.saveAddress)
	m.HandleFunc("POST /notify", h.notify)
	m.HandleFunc("GET /activity", h.activity)
	m.HandleFunc("GET /storage", h.storage)
	m.HandleFunc("POST /audit", h.report)
	m.HandleFunc("/control/", h.control)
	return m
}

func (h *Helper) identity(w http.ResponseWriter, _ *http.Request) {
	id, err := identity.Existing(h.StateDir)
	if err != nil {
		refuse(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	reply(w, map[string]any{"node_id": id.NodeID, "public_key": []byte(id.PublicKey), "fingerprint": id.Fingerprint})
}

func (h *Helper) certificate(w http.ResponseWriter, r *http.Request) {
	if raw, ok := body(w, r, 1); !ok || len(raw) != 0 {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	id, key, err := identity.Signer(h.StateDir)
	if err != nil {
		refuse(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	// The main process chooses the subject and the lifetime; the caller
	// cannot obtain a certificate that outlives its own access.
	der, _, err := federation.NodeCertificate(id, key, h.now())
	if err != nil {
		refuse(w, http.StatusInternalServerError, "failed")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(der)
}

// The exact text TLS 1.3 signs in a CertificateVerify message (RFC 8446,
// section 4.4.3): 64 spaces, a context string, a zero byte, the transcript hash.
var handshakeContexts = [][]byte{[]byte("TLS 1.3, server CertificateVerify"), []byte("TLS 1.3, client CertificateVerify")}

// HandshakeInput reports whether message is what a TLS 1.3 handshake signs.
func HandshakeInput(message []byte) bool {
	const pad = 64
	if len(message) < pad || strings.Trim(string(message[:pad]), " ") != "" {
		return false
	}
	rest := message[pad:]
	for _, context := range handshakeContexts {
		if bytes.HasPrefix(rest, context) {
			tail := rest[len(context):]
			return len(tail) > 1 && tail[0] == 0 && (len(tail) == 1+32 || len(tail) == 1+48)
		}
	}
	return false
}

func (h *Helper) sign(w http.ResponseWriter, message []byte) {
	_, key, err := identity.Signer(h.StateDir)
	if err != nil {
		refuse(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(ed25519.Sign(key, message))
}

func (h *Helper) handshake(w http.ResponseWriter, r *http.Request) {
	raw, ok := body(w, r, maxHandshake)
	if !ok {
		return
	}
	if !HandshakeInput(raw) {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	h.sign(w, raw)
}

func (h *Helper) message(w http.ResponseWriter, r *http.Request) {
	raw, ok := body(w, r, federation.MaxSignedMessage)
	if !ok {
		return
	}
	if !federation.SignableMessage(raw) {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	if federation.PairingLocked(h.StateDir) && !federation.ApprovedPeerReply(h.StateDir, raw) {
		refuse(w, http.StatusForbidden, "locked")
		return
	}
	h.sign(w, raw)
}

func (h *Helper) node(w http.ResponseWriter, r *http.Request) {
	n, ready := h.Node(r.Context())
	if !ready {
		refuse(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	reply(w, n)
}

func (h *Helper) metrics(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res := q.Get("res")
	if metrics.Limit(res) == 0 {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	since, err := strconv.ParseUint(q.Get("since"), 10, 64)
	epoch := q.Get("epoch")
	if err != nil || len(epoch) > 64 || !flag(q.Get("static")) || !flag(q.Get("series")) {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	reply(w, h.Metrics(res, since, epoch, q.Get("static") == "1", q.Get("series") == "1"))
}

func flag(v string) bool { return v == "0" || v == "1" }

type addRequest struct {
	Peer       federation.Peer `json:"peer"`
	Introduced bool            `json:"introduced"`
	Window     int64           `json:"window,omitempty"`
}

func (h *Helper) registryAdd(w http.ResponseWriter, r *http.Request) {
	raw, ok := body(w, r, maxSmallBody)
	if !ok {
		return
	}
	var req addRequest
	if !strict(raw, &req) || !federation.ValidPeer(req.Peer) || req.Introduced != (req.Peer.IntroducedBy != "") {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	self, err := identity.Existing(h.StateDir)
	if err != nil {
		refuse(w, http.StatusServiceUnavailable, "not-ready")
		return
	}
	if req.Peer.Fingerprint == self.Fingerprint || req.Peer.NodeID == self.NodeID {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// The lock is the administrator's, kept here: a network process that has
	// been taken over cannot add a server to a locked node.
	if federation.PairingLocked(h.StateDir) {
		refuse(w, http.StatusConflict, "locked")
		return
	}
	files := federation.FileRegistry{Dir: h.StateDir}
	already := false
	if req.Introduced {
		peers, e := federation.Peers(h.StateDir)
		if e != nil {
			refuse(w, http.StatusServiceUnavailable, "not-ready")
			return
		}
		if _, known := peers[req.Peer.IntroducedBy]; !known || !h.AcceptIntroductions {
			refuse(w, http.StatusConflict, "introductions-off")
			return
		}
		already, err = files.AddIntroduced(req.Peer, req.Window)
	} else {
		err = files.Add(req.Peer, req.Window)
	}
	switch {
	case errors.Is(err, federation.ErrDirectRequired):
		refuse(w, http.StatusConflict, "direct-required")
		return
	case errors.Is(err, federation.ErrLocked):
		refuse(w, http.StatusConflict, "locked")
		return
	case errors.Is(err, federation.ErrEnrolled):
		refuse(w, http.StatusConflict, "enrolled")
		return
	case errors.Is(err, federation.ErrPeerLimit):
		refuse(w, http.StatusConflict, "limit")
		return
	case err != nil:
		refuse(w, http.StatusInternalServerError, "failed")
		return
	}
	if err := h.SyncMirror(); err != nil {
		refuse(w, http.StatusInternalServerError, "failed")
		return
	}
	if !already && h.Audit != nil {
		how := "paired"
		if req.Introduced {
			how = "introduced"
		}
		h.Audit(audit.PeerAdded, audit.Server, req.Peer.Fingerprint, how)
	}
	reply(w, map[string]bool{"already": already})
}

// registryEndpoint records a new address for a server that is already
// enrolled. The key and node ID must match the registry; nothing is added.
// The pairing lock does not apply: no server joins and no key changes, and a
// locked cluster must survive a new DHCP lease (D-028).
func (h *Helper) registryEndpoint(w http.ResponseWriter, r *http.Request) {
	raw, ok := body(w, r, maxSmallBody)
	if !ok {
		return
	}
	var req struct {
		Pin      string `json:"pin"`
		Node     string `json:"node"`
		Endpoint string `json:"endpoint"`
	}
	if !strict(raw, &req) || !federation.ValidPeer(federation.Peer{NodeID: req.Node, Fingerprint: req.Pin, Endpoint: req.Endpoint}) {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.moved.allow(h.now()) {
		refuse(w, http.StatusTooManyRequests, "rate")
		return
	}
	changed, err := federation.FileRegistry{Dir: h.StateDir}.MoveEndpoint(req.Pin, req.Node, req.Endpoint)
	switch {
	case errors.Is(err, federation.ErrNotEnrolled):
		refuse(w, http.StatusConflict, "not-enrolled")
		return
	case err != nil:
		refuse(w, http.StatusInternalServerError, "failed")
		return
	}
	// The registry has changed even if the copy below fails, so record it now.
	if changed && h.Audit != nil {
		h.Audit(audit.AddressChanged, audit.Peer, req.Pin, "")
	}
	// Refresh the copy also when nothing changed: an earlier request may have
	// saved the registry and then failed here, and a retry must repair the
	// copy before it is acknowledged.
	if err := h.SyncMirror(); err != nil {
		refuse(w, http.StatusInternalServerError, "failed")
		return
	}
	reply(w, map[string]bool{"changed": changed})
}

func (h *Helper) registryRemoveIntroduced(w http.ResponseWriter, r *http.Request) {
	raw, ok := body(w, r, maxSmallBody)
	if !ok {
		return
	}
	var req struct {
		Pin  string `json:"pin"`
		Node string `json:"node"`
		By   string `json:"by"`
	}
	if !strict(raw, &req) || req.By == "" ||
		!federation.ValidPeer(federation.Peer{NodeID: req.Node, Fingerprint: req.Pin, IntroducedBy: req.By, Endpoint: "10.0.0.1:1"}) {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	removed, err := federation.FileRegistry{Dir: h.StateDir}.RemoveIntroduced(req.Pin, req.Node, req.By)
	if err == nil {
		err = h.SyncMirror()
	}
	if err != nil {
		refuse(w, http.StatusInternalServerError, "failed")
		return
	}
	reply(w, map[string]bool{"removed": removed})
}

func (h *Helper) savePairing(w http.ResponseWriter, r *http.Request) {
	raw, ok := body(w, r, maxPairingFile)
	if !ok {
		return
	}
	if !json.Valid(raw) {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := writeAtomic(h.StateDir, federation.PairingFile, raw, nil); err != nil {
		refuse(w, http.StatusInternalServerError, "failed")
		return
	}
	reply(w, true)
}

func (h *Helper) saveAddress(w http.ResponseWriter, r *http.Request) {
	raw, ok := body(w, r, 64)
	if !ok {
		return
	}
	addr := string(raw)
	if federation.LANEndpoint(addr) != nil {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// As in a single process: once paired, the address is changed only when
	// this server no longer has the saved one and does have the new one.
	if peers, err := federation.Peers(h.StateDir); err != nil || len(peers) != 0 {
		if _, e := os.Lstat(filepath.Join(h.StateDir, federation.AddressFile)); e == nil || err != nil {
			if err != nil || !h.lostAddress(addr) {
				refuse(w, http.StatusConflict, "paired")
				return
			}
		}
	}
	err := federation.SaveAddress(h.StateDir, addr)
	if err == nil {
		err = h.SyncMirror()
	}
	if err != nil {
		refuse(w, http.StatusInternalServerError, "failed")
		return
	}
	reply(w, true)
}

// lostAddress reports whether the saved cluster address is gone from this
// server's interfaces while addr is assigned: the only case in which a paired
// server's address may be replaced.
func (h *Helper) lostAddress(addr string) bool {
	if h.Assigned == nil {
		return false
	}
	assigned, err := h.Assigned()
	saved := federation.ListenAddress(h.StateDir, "")
	return err == nil && saved != "" && !slices.Contains(assigned, saved) && slices.Contains(assigned, addr)
}

// printable keeps letters, digits, spaces and ordinary punctuation.
func printable(s string, limit int) string {
	out := make([]rune, 0, len(s))
	for _, c := range s {
		if len(out) == limit {
			break
		}
		if c >= ' ' && c != 0x7f && c != '<' && c != '>' {
			out = append(out, c)
		}
	}
	return string(out)
}

func (h *Helper) notify(w http.ResponseWriter, r *http.Request) {
	raw, ok := body(w, r, maxSmallBody)
	if !ok {
		return
	}
	var req struct {
		Title   string `json:"title"`
		Message string `json:"message"`
	}
	if !strict(raw, &req) || req.Title == "" {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	if h.Notify != nil {
		h.Notify(printable(req.Title, maxTitle), printable(req.Message, maxMessage))
	}
	reply(w, true)
}

func (h *Helper) activity(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	since, err := strconv.ParseUint(q.Get("since"), 10, 64)
	if err != nil || len(q.Get("epoch")) > 64 || h.Activity == nil {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	reply(w, h.Activity(q.Get("epoch"), since))
}

func (h *Helper) storage(w http.ResponseWriter, _ *http.Request) {
	if h.Storage == nil {
		refuse(w, http.StatusNotFound, "no storage report")
		return
	}
	reply(w, h.Storage())
}

// reportable lists the activity entries the network process may write, and
// who they are attributed to. They describe what happened inside the pairing
// exchange, which only that process sees. Everything the main process does
// itself (adding and removing servers, the lock, workload controls,
// profiles, tasks) it records itself, and is not accepted here.
var reportable = map[string]string{
	audit.PairingRequested:    audit.Administrator,
	audit.PairingApproved:     audit.Administrator,
	audit.PairingDeclined:     audit.Administrator,
	audit.PairingCancelled:    audit.Administrator,
	audit.IntroductionRefused: audit.Peer,
}

// reportableDetail lists the fixed detail texts the network process may
// send with each kind of entry. "identity not confirmed" goes only with a
// refused introduction (federation/introduce.go; candidate review M-07).
func reportableDetail(kind, detail string) bool {
	switch detail {
	case "", "pairing locked", "introductions off", "10-digit code":
		return true
	case "identity not confirmed", "direct pairing required":
		return kind == audit.IntroductionRefused
	}
	return false
}

// limiter allows a burst of entries and then one every two seconds, so a
// network process that has been taken over cannot flush the record quickly.
type limiter struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

func (l *limiter) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	const burst = 40
	if l.last.IsZero() {
		l.tokens = burst
	} else {
		l.tokens = min(burst, l.tokens+now.Sub(l.last).Seconds()/2)
	}
	l.last = now
	if l.tokens < 1 {
		return false
	}
	l.tokens--
	return true
}

func (h *Helper) report(w http.ResponseWriter, r *http.Request) {
	raw, ok := body(w, r, maxSmallBody)
	if !ok {
		return
	}
	var req struct {
		Kind    string `json:"kind"`
		Subject string `json:"subject"`
		Detail  string `json:"detail"`
	}
	actor, known := "", false
	if strict(raw, &req) {
		actor, known = reportable[req.Kind]
	}
	if !known || !fingerprintPattern.MatchString(req.Subject) || !reportableDetail(req.Kind, req.Detail) {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	if !h.reported.allow(h.now()) {
		refuse(w, http.StatusTooManyRequests, "slow-down")
		return
	}
	if h.Audit != nil {
		h.Audit(req.Kind, actor, req.Subject, req.Detail)
	}
	reply(w, true)
}

var fingerprintPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// control hands a relayed request from an enrolled server to the same code
// that served /v1/control/ in a single process. The caller's node ID comes
// from the network process, so it is checked against the registry here.
func (h *Helper) control(w http.ResponseWriter, r *http.Request) {
	actor := r.Header.Get(CallerHeader)
	peers, err := federation.Peers(h.StateDir)
	enrolled := false
	if err == nil && len(actor) == 36 {
		for _, p := range peers {
			enrolled = enrolled || p.NodeID == actor
		}
	}
	if !enrolled || h.Control == nil {
		refuse(w, http.StatusForbidden, "peer authorization failed")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/control/")
	if rest == "" || strings.Contains(rest, "..") || strings.Contains(rest, "//") {
		http.NotFound(w, r)
		return
	}
	inner := r.Clone(r.Context())
	inner.Header.Del(CallerHeader)
	inner.URL.Path = "/v1/control/" + rest
	inner.RequestURI = ""
	h.Control(actor, w, inner)
}

// Server returns an HTTP server for the helper with conservative limits.
// Responses may be long (an archive being relayed), so only reading the
// request is bounded in time.
func (h *Helper) Server() *http.Server {
	return &http.Server{Handler: h.Handler(), ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10}
}

type finishRequest struct {
	Window int64  `json:"window"`
	Pin    string `json:"pin"`
}

func (h *Helper) registryFinish(w http.ResponseWriter, r *http.Request) {
	raw, ok := body(w, r, maxSmallBody)
	if !ok {
		return
	}
	var req finishRequest
	if !strict(raw, &req) || req.Window <= 0 || len(req.Pin) != 64 {
		refuse(w, http.StatusBadRequest, "rejected")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.AcceptIntroductions {
		reply(w, false)
		return
	}
	closed, err := (federation.FileRegistry{Dir: h.StateDir}).FinishEnrollment(req.Window, req.Pin)
	if err != nil || (closed && h.SyncMirror() != nil) {
		refuse(w, http.StatusInternalServerError, "failed")
		return
	}
	if closed && h.Audit != nil {
		h.Audit(audit.PairingLocked, audit.Server, "", "completed")
	}
	reply(w, closed)
}
