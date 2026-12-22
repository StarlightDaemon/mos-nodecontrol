package privsep

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/storage"
)

// Client is the network process's side of the helper channel. It implements
// the seams the federation code offers (federation/seams.go), so that code
// runs unchanged without a key, a state directory or a sampler of its own.
type Client struct {
	http *http.Client

	mu      sync.Mutex
	id      *identity.Identity
	facts   Facts
	factsAt time.Time
}

// NewClient returns a client that asks over link.
func NewClient(link *Link) *Client { return &Client{http: link.Client()} }

const helperURL = "http://helper"

// call sends one request and returns the answer body, or an error that
// carries the helper's short refusal code.
func (c *Client) call(ctx context.Context, method, path string, body []byte, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, helperURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, refusal(strings.TrimSpace(string(out[:min(len(out), 64)])))
	}
	return out, nil
}

// refusal is the helper's answer to a request it did not carry out.
type refusal string

func (r refusal) Error() string { return "refused by the main process: " + string(r) }

func short(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 5*time.Second)
}

// Public implements federation.Keys. The identity never changes while the
// agent runs, so it is asked for once.
func (c *Client) Public() (*identity.Identity, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.id != nil {
		return c.id, nil
	}
	ctx, cancel := short(context.Background())
	defer cancel()
	raw, err := c.call(ctx, http.MethodGet, "/identity", nil, 4096)
	if err != nil {
		return nil, err
	}
	var v struct {
		NodeID      string `json:"node_id"`
		PublicKey   []byte `json:"public_key"`
		Fingerprint string `json:"fingerprint"`
	}
	if json.Unmarshal(raw, &v) != nil || len(v.PublicKey) != ed25519.PublicKeySize || fmt.Sprintf("%x", sha256.Sum256(v.PublicKey)) != v.Fingerprint {
		return nil, errors.New("invalid identity answer")
	}
	c.id = &identity.Identity{NodeID: v.NodeID, PublicKey: v.PublicKey, Fingerprint: v.Fingerprint}
	return c.id, nil
}

// Signing implements federation.Keys.
func (c *Client) Signing() (*identity.Identity, error) { return c.Public() }

func (c *Client) signature(path string, message []byte) ([]byte, error) {
	ctx, cancel := short(context.Background())
	defer cancel()
	sig, err := c.call(ctx, http.MethodPost, path, message, ed25519.SignatureSize+1)
	if err == nil && len(sig) != ed25519.SignatureSize {
		err = errors.New("invalid signature answer")
	}
	return sig, err
}

// Sign implements federation.Keys for discovery and pairing messages.
func (c *Client) Sign(message []byte) ([]byte, error) { return c.signature("/sign/message", message) }

// Certificate implements federation.Keys: the main process issues the
// certificate and signs each handshake; the key stays there.
func (c *Client) Certificate(time.Time) (*tls.Certificate, error) {
	id, err := c.Public()
	if err != nil {
		return nil, err
	}
	ctx, cancel := short(context.Background())
	defer cancel()
	der, err := c.call(ctx, http.MethodPost, "/sign/certificate", nil, 4096)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	signer := federation.HandshakeSigner{Key: id.PublicKey, With: func(m []byte) ([]byte, error) { return c.signature("/sign/handshake", m) }}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: signer, Leaf: leaf}, nil
}

// Add implements federation.Registry.
func (c *Client) Add(peer federation.Peer, window int64) error {
	_, err := c.add(peer, false, window)
	return err
}

// AddIntroduced implements federation.Registry.
func (c *Client) AddIntroduced(peer federation.Peer, window int64) (bool, error) {
	return c.add(peer, true, window)
}

func (c *Client) add(peer federation.Peer, introduced bool, window int64) (bool, error) {
	raw, _ := json.Marshal(addRequest{Peer: peer, Introduced: introduced, Window: window})
	ctx, cancel := short(context.Background())
	defer cancel()
	out, err := c.call(ctx, http.MethodPost, "/registry/add", raw, 256)
	var code refusal
	switch {
	case errors.As(err, &code) && code == "enrolled":
		return false, federation.ErrEnrolled
	case errors.As(err, &code) && code == "limit":
		return false, federation.ErrPeerLimit
	case errors.As(err, &code) && code == "locked":
		return false, federation.ErrLocked
	case errors.As(err, &code) && code == "direct-required":
		return false, federation.ErrDirectRequired
	case err != nil:
		return false, err
	}
	var answer struct {
		Already bool `json:"already"`
	}
	_ = json.Unmarshal(out, &answer)
	return answer.Already, nil
}

// RemoveIntroduced implements federation.Registry.
func (c *Client) RemoveIntroduced(pin, node, by string) (bool, error) {
	raw, _ := json.Marshal(map[string]string{"pin": pin, "node": node, "by": by})
	ctx, cancel := short(context.Background())
	defer cancel()
	out, err := c.call(ctx, http.MethodPost, "/registry/remove-introduced", raw, 256)
	if err != nil {
		return false, err
	}
	var answer struct {
		Removed bool `json:"removed"`
	}
	_ = json.Unmarshal(out, &answer)
	return answer.Removed, nil
}

// MoveEndpoint implements federation.Registry.
func (c *Client) MoveEndpoint(pin, node, endpoint string) (bool, error) {
	raw, _ := json.Marshal(map[string]string{"pin": pin, "node": node, "endpoint": endpoint})
	ctx, cancel := short(context.Background())
	defer cancel()
	out, err := c.call(ctx, http.MethodPost, "/registry/endpoint", raw, 256)
	var code refusal
	switch {
	case errors.As(err, &code) && code == "not-enrolled":
		return false, federation.ErrNotEnrolled
	case err != nil:
		return false, err
	}
	var answer struct {
		Changed bool `json:"changed"`
	}
	_ = json.Unmarshal(out, &answer)
	return answer.Changed, nil
}

// SaveAddress is federation.Network.Save: the main process stores the
// cluster address and refreshes this process's copy before it answers.
func (c *Client) SaveAddress(_, addr string) error {
	ctx, cancel := short(context.Background())
	defer cancel()
	_, err := c.call(ctx, http.MethodPut, "/state/address", []byte(addr), 64)
	return err
}

// Saved is federation.Overview.Saved: hand the waiting pairing requests to
// the main process so they survive a restart.
func (c *Client) Saved(name string, content []byte) error {
	if name != federation.PairingFile {
		return federation.ErrPairingStorage
	}
	ctx, cancel := short(context.Background())
	defer cancel()
	raw, err := c.call(ctx, http.MethodPut, "/state/pairing", content, 65)
	if err != nil || len(raw) > 64 || strings.TrimSpace(string(raw)) != "true" {
		return federation.ErrPairingStorage
	}
	return nil
}

// Notify asks for a MOS notification, best effort.
func (c *Client) Notify(_, _ string) {
	go func() {
		ctx, cancel := short(context.Background())
		defer cancel()
		_, _ = c.call(ctx, http.MethodPost, "/notify", nil, 64)
	}()
}

// Facts returns what this server says about itself, reused for two seconds
// so a burst of announcements and requests is one question.
func (c *Client) Facts() Facts {
	c.mu.Lock()
	if time.Since(c.factsAt) < 2*time.Second {
		defer c.mu.Unlock()
		return c.facts
	}
	c.mu.Unlock()
	ctx, cancel := short(context.Background())
	defer cancel()
	raw, err := c.call(ctx, http.MethodGet, "/facts", nil, 4096)
	c.mu.Lock()
	defer c.mu.Unlock()
	var f Facts
	if err == nil && json.Unmarshal(raw, &f) == nil {
		c.facts, c.factsAt = f, time.Now()
	}
	return c.facts
}

// Report presents Facts as the health report the federation code reads.
func (c *Client) Report() health.Report {
	f := c.Facts()
	r := health.Report{Hostname: f.Hostname, Status: f.Status, PluginVersion: f.PluginVersion, MOSVersion: f.MOSVersion}
	if f.NodeID != "" {
		r.NodeID = &f.NodeID
	}
	return r
}

// Node is federation.Overview.Local.
func (c *Client) Node(ctx context.Context) (federation.Node, bool) {
	ctx, cancel := short(ctx)
	defer cancel()
	raw, err := c.call(ctx, http.MethodGet, "/node", nil, 4<<20)
	var n federation.Node
	if err != nil || json.Unmarshal(raw, &n) != nil {
		return federation.Node{}, false
	}
	return n, true
}

// Metrics is federation.Overview.MetricsFrom.
func (c *Client) Metrics(res string, since uint64, epoch string, static, series bool) federation.NodeMetrics {
	q := url.Values{"res": {res}, "since": {strconv.FormatUint(since, 10)}, "epoch": {epoch}, "static": {bit(static)}, "series": {bit(series)}}
	ctx, cancel := short(context.Background())
	defer cancel()
	var n federation.NodeMetrics
	if raw, err := c.call(ctx, http.MethodGet, "/metrics?"+q.Encode(), nil, 4<<20); err == nil {
		_ = json.Unmarshal(raw, &n)
	}
	return n
}

func bit(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// forwarded lists the request headers a relayed control request may carry.
// Everything else from the LAN is dropped before the main process sees it.
//
// Nodecontrol-Signature is the sending server's root process's signature on
// the request (package control, D-041). This process cannot make one and the
// main process checks it; it is only carried here.
var forwarded = []string{"Content-Type", "Content-Length", "If-Match", "Range", "Accept-Encoding", "Idempotency-Key", "Nodecontrol-Signature"}

// Control is federation.Overview.Control: relay an enrolled server's
// /v1/control/ request to the main process, naming the caller.
func (c *Client) Control(actor string, w http.ResponseWriter, r *http.Request) {
	proxy := httputil.ReverseProxy{
		Transport:     c.http.Transport,
		FlushInterval: -1,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL = &url.URL{Scheme: "http", Host: "helper", Path: "/control/" + strings.TrimPrefix(p.In.URL.Path, "/v1/control/"), RawQuery: p.In.URL.RawQuery}
			p.Out.Host = "helper"
			p.Out.Header = http.Header{}
			for _, name := range forwarded {
				if v := p.In.Header.Get(name); v != "" {
					p.Out.Header.Set(name, v)
				}
			}
			p.Out.Header.Set(CallerHeader, actor)
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "this server is restarting", http.StatusServiceUnavailable)
		},
	}
	proxy.ServeHTTP(w, r)
}

// Audit is federation.Overview.Audit: report one entry of the pairing
// exchange for the activity record. The actor is decided by the main
// process, so the argument is not sent.
func (c *Client) Audit(kind, _, subject, detail string) {
	raw, _ := json.Marshal(map[string]string{"kind": kind, "subject": subject, "detail": detail})
	go func() {
		ctx, cancel := short(context.Background())
		defer cancel()
		_, _ = c.call(ctx, http.MethodPost, "/audit", raw, 64)
	}()
}

// Activity is federation.Overview.Activity.
func (c *Client) Activity(epoch string, since uint64) audit.Answer {
	q := url.Values{"epoch": {epoch}, "since": {strconv.FormatUint(since, 10)}}
	ctx, cancel := short(context.Background())
	defer cancel()
	out := audit.Answer{Entries: []audit.Entry{}}
	if raw, err := c.call(ctx, http.MethodGet, "/activity?"+q.Encode(), nil, 1<<20); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

// Storage is federation.Overview.Storage. A failed call gives the empty
// report, which the page shows as "not read yet".
func (c *Client) Storage() storage.Answer {
	ctx, cancel := short(context.Background())
	defer cancel()
	out := storage.Answer{SMART: "none", Disks: []storage.Disk{}, Pools: []storage.Pool{}, History: "none"}
	if raw, err := c.call(ctx, http.MethodGet, "/storage", nil, 256<<10); err == nil {
		var got storage.Answer
		if json.Unmarshal(raw, &got) == nil {
			out = storage.Clean(got)
		}
	}
	return out
}

// View checks the current link before serving detailed inventory.
func (c *Client) View(ctx context.Context, p federation.Peer) (bool, error) {
	ctx, cancel := short(ctx)
	defer cancel()
	out, err := c.call(ctx, http.MethodGet, "/registry/view?node="+url.QueryEscape(p.NodeID)+"&pin="+url.QueryEscape(p.Fingerprint), nil, 32)
	if err != nil {
		return false, err
	}
	var full bool
	err = json.Unmarshal(out, &full)
	return full, err
}

func (c *Client) FinishEnrollment(window int64, pin string) (bool, error) {
	raw, _ := json.Marshal(finishRequest{Window: window, Pin: pin})
	ctx, cancel := short(context.Background())
	defer cancel()
	out, err := c.call(ctx, http.MethodPost, "/registry/finish", raw, 128)
	if err != nil {
		return false, err
	}
	var closed bool
	err = json.Unmarshal(out, &closed)
	return closed, err
}
