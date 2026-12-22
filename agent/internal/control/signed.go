package control

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
)

// Signed control messages (OL-052, D-041).
//
// With two processes, every control request and answer between two servers
// passes through each server's unprivileged network process. TLS ends there,
// so TLS alone no longer tells a root process who wrote a message. Here the
// sending root process signs each control request with the node's key, the
// answering root process signs its answer, and each root process checks the
// other's signature against the key in its own registry. The network
// processes carry the bytes: they can still drop, delay or repeat a message,
// but not write or change one.
//
// What is signed is plain text that starts with a fixed label. It is neither
// of the shapes the helper signs for the network process (a TLS handshake
// starts with 64 spaces; a discovery or pairing message is one JSON object),
// so the network process cannot get such a signature from the helper.

const (
	// SignatureHeader carries a request's signature, AnswerHeader an
	// answer's. The network process forwards both and can make neither.
	SignatureHeader = "Nodecontrol-Signature"
	AnswerHeader    = "Nodecontrol-Answer-Signature"

	requestLabel = "mos-nodecontrol control request v1"
	answerLabel  = "mos-nodecontrol control answer v1"

	// SignersFile records, per node ID, the key of every server whose
	// signature this root process has verified. It is in the state folder,
	// written by the root process only and never copied to the network
	// process.
	SignersFile = "control-signers.json"
	maxSigners  = 256

	// maxSignedBody bounds a signed request body; the largest typed control
	// request is 128 KiB.
	maxSignedBody = 256 << 10
	maxAnswer     = 4 << 20
)

// Requests that make this server take a placement or a workload are never
// accepted without a signature, whoever sends them.
var signedOnly = map[string]bool{"placement": true, "compose-placement": true, "prepare": true, "commit": true,
	"network-plan-facts": true, "network-placement": true, "network-preflight": true,
	"network-plan-placement": true, "network-prepare": true, "network-commit": true,
	"protected-plan-facts": true, "protected-placement": true, "protected-preflight": true,
	"protected-plan-placement": true, "protected-prepare": true, "protected-commit": true,
	"protected-verify-activation":  true,
	"protected-compose-placement":  true,
	"network-protected-plan-facts": true, "network-protected-placement": true, "network-protected-preflight": true,
	"network-protected-plan-placement": true, "network-protected-prepare": true, "network-protected-commit": true,
	"vm-host": true, "vm-order": true, "vm-ready": true, "return-proof": true,
	"preflight": true, "plan-placement": true, "verify-activation": true, "placement-proof": true,
	// plan-facts observes ownership without creating the ledger.
	"plan-facts": true,
	// links and removal-notice (D-066) only inform an administrator, but
	// are new: the list of links and a suggestion must come from the
	// server's own root process.
	"links": true, "removal-notice": true, "disconnect-check": true, "disconnect": true,
	// tags (D-067): a destination's placement tags decide whether a move
	// may go there, so they must come from its root process.
	"tags": true,
	// maintenance-ticket and maintenance (D-069) end in MOS restarting,
	// shutting down or updating: only ever signed.
	"maintenance-ticket": true, "maintenance": true,
	// deploy (D-073) creates a Compose project through MOS: only signed.
	"deploy": true,
	// terminal (D-074) reads this server's state for a linked server: only
	// signed, and off until an administrator here turns it on.
	"terminal": true}

// Answers that may come without a signature from a server that has never
// signed (0.9.15 or older): they report on that server's own workloads and
// tasks and decide nothing about a move.
var unsignedAnswerOK = map[string]bool{"command": true}

var errSignature = errors.New("the control message is not correctly signed by the paired server")

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func digest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// requestText is what the sender signs. Every field is fixed in form (node
// IDs, a method, a path without line breaks, base64 and hex), so the lines
// cannot run into one another.
func requestText(from, to, method, path, nonce string, body []byte) []byte {
	return []byte(strings.Join([]string{requestLabel, from, to, method, path, nonce, digest(body)}, "\n"))
}

// answerText binds an answer to the one request it answers: the request's
// nonce and body, and the status with the answer's body.
func answerText(from, to, method, path, nonce string, request []byte, status int, body []byte) []byte {
	return []byte(strings.Join([]string{answerLabel, from, to, method, path, nonce, digest(request), strconv.Itoa(status), digest(body)}, "\n"))
}

type signature struct {
	key   ed25519.PublicKey
	nonce string
	sig   []byte
}

// parseSignature reads "v1;k=<key>;n=<nonce>;s=<signature>" (an answer has no
// nonce of its own).
func parseSignature(v string, withNonce bool) (signature, bool) {
	var out signature
	parts := strings.Split(v, ";")
	want := 3
	if withNonce {
		want = 4
	}
	if len(v) > 512 || len(parts) != want || parts[0] != "v1" {
		return out, false
	}
	field := func(part, name string) ([]byte, bool) {
		if !strings.HasPrefix(part, name+"=") {
			return nil, false
		}
		raw, err := base64.RawURLEncoding.DecodeString(part[len(name)+1:])
		return raw, err == nil
	}
	key, ok := field(parts[1], "k")
	if !ok || len(key) != ed25519.PublicKeySize {
		return out, false
	}
	out.key = key
	last := parts[2]
	if withNonce {
		nonce, ok := field(parts[2], "n")
		if !ok || len(nonce) != 16 {
			return out, false
		}
		out.nonce = parts[2][2:]
		last = parts[3]
	}
	sig, ok := field(last, "s")
	if !ok || len(sig) != ed25519.SignatureSize {
		return out, false
	}
	out.sig = sig
	return out, true
}

func validPath(path string) bool {
	return path != "" && len(path) <= 200 && !strings.ContainsAny(path, "\r\n\x00")
}

// signers is the root process's own record of which servers sign.
type signers struct {
	Version int               `json:"version"`
	Signers map[string]string `json:"signers"`
}

var signersMu sync.Mutex

func (s *Service) readSigners() (signers, error) {
	out := signers{Version: 1, Signers: map[string]string{}}
	f, err := os.OpenFile(filepath.Join(s.Config.StateDir, SignersFile), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, errors.New("the record of signing servers cannot be read")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 64<<10))
	var saved signers
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.Version != 1 || len(saved.Signers) > maxSigners {
		return out, errors.New("the record of signing servers is damaged")
	}
	for node, pin := range saved.Signers {
		if !id(node) || len(pin) != 64 {
			return out, errors.New("the record of signing servers is damaged")
		}
		out.Signers[node] = pin
	}
	return out, nil
}

// signerOf returns the key fingerprint recorded for a server, or "" when it
// has never signed. A record that cannot be read is an error: the caller
// then refuses, because "never signed" must not be guessed.
func (s *Service) signerOf(node string) (string, error) {
	signersMu.Lock()
	defer signersMu.Unlock()
	saved, err := s.readSigners()
	return saved.Signers[node], err
}

// remember records, before the message is acted on, that this server signs.
// From then on nothing unsigned is accepted in its name, and no other key.
func (s *Service) remember(node, pin string) error {
	signersMu.Lock()
	defer signersMu.Unlock()
	saved, err := s.readSigners()
	if err != nil {
		return err
	}
	if old := saved.Signers[node]; old != "" {
		if old != pin {
			return errSignature
		}
		return nil
	}
	if len(saved.Signers) >= maxSigners {
		return errors.New("the record of signing servers is full")
	}
	saved.Signers[node] = pin
	raw, _ := json.Marshal(saved)
	f, err := os.CreateTemp(s.Config.StateDir, ".signers-")
	if err != nil {
		return errors.New("the record of signing servers cannot be saved")
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(raw, '\n')); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(s.Config.StateDir, SignersFile))
	}
	if err == nil {
		err = syncDir(s.Config.StateDir)
	}
	if err != nil {
		return errors.New("the record of signing servers cannot be saved")
	}
	return nil
}

// enrolledPin returns the key fingerprint this server's own registry holds
// for a node ID.
func (s *Service) enrolledPin(node string) (string, error) {
	peers, err := federation.Peers(s.Config.StateDir)
	if err != nil {
		return "", err
	}
	found := ""
	for pin, p := range peers {
		if p.NodeID == node {
			if found != "" {
				return "", errors.New("two enrolled servers share a node ID")
			}
			found = pin
		}
	}
	if found == "" {
		return "", errors.New("node is not enrolled")
	}
	return found, nil
}

// verifyFrom checks one signature in a server's name: the key is the one in
// the registry for that node ID, it is the key that server signed with
// before (if it did), and the signature fits the text.
func (s *Service) verifyFrom(node string, sig signature, text []byte) error {
	pin, err := s.enrolledPin(node)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(sig.key)
	if hex.EncodeToString(sum[:]) != pin || !ed25519.Verify(sig.key, text, sig.sig) {
		return errSignature
	}
	return s.remember(node, pin)
}

// signWith loads the node's key and signs. Only the root process can: the
// key file is not readable by the network process.
func (s *Service) signWith(text func(self string) []byte) (ed25519.PublicKey, []byte, error) {
	ident, key, err := identity.Signer(s.Config.StateDir)
	if err != nil {
		return nil, nil, errors.New("this server's key is not available for signing")
	}
	return ident.PublicKey, ed25519.Sign(key, text(ident.NodeID)), nil
}

// signRequest adds this server's signature to an outgoing control request
// and returns the nonce the answer must be bound to.
func (s *Service) signRequest(req *http.Request, node, path string, body []byte) (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	nonce := b64(raw)
	pub, sig, err := s.signWith(func(self string) []byte { return requestText(self, node, req.Method, path, nonce, body) })
	if err != nil {
		return "", err
	}
	req.Header.Set(SignatureHeader, "v1;k="+b64(pub)+";n="+nonce+";s="+b64(sig))
	return nonce, nil
}

// checkAnswer applies the rule for an answer to a signed request (D-041):
// a signed answer must verify; an unsigned one is taken only from a server
// that has never signed, and then only where it decides nothing about a move.
func (s *Service) checkAnswer(node, method, path, nonce string, request []byte, status int, header string, body []byte) error {
	if header != "" {
		sig, ok := parseSignature(header, false)
		if !ok {
			return errSignature
		}
		return s.verifyFrom(node, sig, answerText(node, s.NodeID(), method, path, nonce, request, status, body))
	}
	pinned, err := s.signerOf(node)
	if err != nil {
		return err
	}
	if pinned != "" {
		s.refused(node, "unsigned answer")
		return errors.New("the other server's answer was not signed, and that server has signed before; nothing was done")
	}
	if !unsignedAnswerOK[path] {
		return errors.New("the other server does not sign its control messages; update MOS NodeControl on it first")
	}
	s.unsigned(node)
	return nil
}

// admit applies the rule for an incoming control request (D-041). It returns
// the request's signature when there is a valid one; the answer is then
// signed too.
func (s *Service) admit(actor, path string, r *http.Request) (*signature, []byte, error) {
	header := r.Header.Get(SignatureHeader)
	if header == "" {
		pinned, err := s.signerOf(actor)
		if err != nil {
			return nil, nil, err
		}
		if pinned != "" {
			s.refused(actor, "unsigned request")
			return nil, nil, errors.New("this request is not signed, and the server it names has signed before; refused")
		}
		if signedOnly[path] || strings.HasPrefix(path, vmWirePrefix) {
			return nil, nil, errors.New("this server takes a workload or a placement only from a server that signs its control messages; update MOS NodeControl on the sending server")
		}
		s.unsigned(actor)
		return nil, nil, nil
	}
	sig, ok := parseSignature(header, true)
	if !ok || !validPath(path) {
		return nil, nil, errSignature
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxSignedBody+1))
	if err != nil || len(body) > maxSignedBody {
		return nil, nil, errors.New("the signed request is too large")
	}
	if err := s.verifyFrom(actor, sig, requestText(actor, s.NodeID(), r.Method, path, sig.nonce, body)); err != nil {
		if errors.Is(err, errSignature) {
			s.refused(actor, "bad signature")
		}
		return nil, nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return &sig, body, nil
}

var (
	refusedMu   sync.Mutex
	refusedLast = map[string]time.Time{}
)

// refused writes a refusal to the activity record, at most once an hour for
// each server and reason, so that a flood cannot fill the record.
func (s *Service) refused(node, why string) { s.noted(audit.ControlRefused, node, why, time.Hour) }

// unsigned writes to the activity record that an unsigned control message
// was taken in a server's name, at most once a day for each server. With a
// server on 0.9.15 or older that is expected. With a server that runs this
// version it means signatures are being lost on the way, which the
// administrator should know.
func (s *Service) unsigned(node string) { s.noted(audit.ControlUnsigned, node, "", 24*time.Hour) }

func (s *Service) noted(kind, node, why string, every time.Duration) {
	if s.recentlyNoted(kind+"|"+node+"|"+why, every) {
		return
	}
	pin, err := s.enrolledPin(node)
	if err != nil {
		pin = ""
	}
	s.audit(kind, audit.Server, pin, why)
}

// recentlyNoted reports whether key was noted less than every ago, and
// notes it now when it was not.
func (s *Service) recentlyNoted(key string, every time.Duration) bool {
	refusedMu.Lock()
	defer refusedMu.Unlock()
	key = s.Config.StateDir + "|" + key
	last, seen := refusedLast[key]
	now := time.Now()
	if seen && now.Sub(last) < every {
		return true
	}
	if len(refusedLast) > 1024 {
		refusedLast = map[string]time.Time{}
	}
	refusedLast[key] = now
	return false
}

// signedAnswer holds the answer to a signed request until it is complete,
// signs it, and sends it. A streamed answer (an archive) is not held: its
// content is checked against the digest in the signed request that asked the
// destination to fetch it.
type signedAnswer struct {
	http.ResponseWriter
	s       *Service
	to      string
	method  string
	path    string
	nonce   string
	request []byte
	status  int
	body    bytes.Buffer
	sent    bool
}

func (a *signedAnswer) WriteHeader(code int) {
	if a.status == 0 && code >= 200 {
		a.status = code
	}
}

func (a *signedAnswer) Write(p []byte) (int, error) {
	if a.sent {
		return 0, errors.New("the answer was already sent")
	}
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.body.Len()+len(p) > maxAnswer {
		return 0, errors.New("the answer is too large to sign")
	}
	return a.body.Write(p)
}

// FlushError sends what there is, signed. The handler that removes a link
// flushes before it reloads the listener.
func (a *signedAnswer) FlushError() error { a.finish(); return nil }

func (a *signedAnswer) finish() {
	if a.sent {
		return
	}
	a.sent = true
	if a.status == 0 {
		a.status = http.StatusOK
	}
	body := a.body.Bytes()
	pub, sig, err := a.s.signWith(func(self string) []byte {
		return answerText(self, a.to, a.method, a.path, a.nonce, a.request, a.status, body)
	})
	if err != nil {
		// Without a signature the answer is worth nothing to a server that
		// expects one, and must not pass for an answer with one that does not.
		a.ResponseWriter.Header().Del("Content-Type")
		a.ResponseWriter.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	a.ResponseWriter.Header().Set(AnswerHeader, "v1;k="+b64(pub)+";s="+b64(sig))
	a.ResponseWriter.WriteHeader(a.status)
	_, _ = a.ResponseWriter.Write(body)
	if f, ok := a.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// signingTransport signs a request that is not sent through rpc: the
// destination's fetch of the archive.
type signingTransport struct {
	base  http.RoundTripper
	s     *Service
	node  string
	path  string
	guard func(io.Reader) io.Reader
}

func (t signingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.guard == nil {
		return nil, errArchiveFile
	}
	out := r.Clone(r.Context())
	if _, err := t.s.signRequest(out, t.node, t.path, nil); err != nil {
		return nil, err
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(out)
	if err == nil && resp != nil && resp.Body != nil {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{t.guard(resp.Body), resp.Body}
	}
	return resp, err
}
