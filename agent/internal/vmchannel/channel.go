// Package vmchannel authenticates a single approved exchange between
// paired main processes over a bounded, already connected byte stream.
// It never listens, dials, enrolls a peer or supplies administrator authority.
package vmchannel

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
)

var errChannel = errors.New("VM peer exchange unavailable")

// Binding is constructed locally on both sides. The initiating TLS client
// is always the source, even for a reply travelling in the other direction.
type Binding struct {
	StateDir    string                      `json:"-"`
	Source      string                      `json:"-"`
	Destination string                      `json:"-"`
	Access      federation.LinkAccess       `json:"-"`
	Current     func(context.Context) error `json:"-"`
}

func (Binding) String() string     { return "[private VM channel]" }
func (b Binding) GoString() string { return b.String() }

func (r Binding) Check(ctx context.Context, peer string) error {
	if ctx.Err() != nil || r.Current == nil || r.StateDir == "" || r.Source == r.Destination ||
		peer == "" || (peer != r.Source && peer != r.Destination) || r.Access.NodeID != peer ||
		r.Access.Review == "" || !r.Access.Allow.Workloads || r.Current(ctx) != nil {
		return errChannel
	}
	access, err := federation.AccessFor(r.StateDir, peer)
	if err != nil || access != r.Access || ctx.Err() != nil {
		return errChannel
	}
	return nil
}

// Each purpose has a separate TLS protocol, exporter and privileged proof.
// Keep the stopped v2 format stable for the disk transport.
type purpose struct{ protocol, exporter, proofPrefix string }

var stopped = purpose{"mos-nodecontrol-stopped-vm/2", "EXPORTER-mos-nodecontrol-stopped-vm-v2", "mos-nodecontrol stopped VM approval v2\n"}
var proposal = purpose{"mos-nodecontrol-stopped-proposal/1", "EXPORTER-mos-nodecontrol-stopped-proposal-v1", "mos-nodecontrol stopped VM proposal v1\n"}
var fence = purpose{"mos-nodecontrol-stopped-fence/1", "EXPORTER-mos-nodecontrol-stopped-fence-v1", "mos-nodecontrol stopped VM fence v1\n"}
var liveProposal = purpose{"mos-nodecontrol-live-proposal/1", "EXPORTER-mos-nodecontrol-live-proposal-v1", "mos-nodecontrol live VM proposal v1\n"}
var liveReply = purpose{"mos-nodecontrol-live-reply/1", "EXPORTER-mos-nodecontrol-live-reply-v1", "mos-nodecontrol live VM reply v1\n"}
var liveState = purpose{"mos-nodecontrol-live-state/1", "EXPORTER-mos-nodecontrol-live-state-v1", "mos-nodecontrol live VM state v1\n"}
var liveDisk = purpose{"mos-nodecontrol-live-disk/1", "EXPORTER-mos-nodecontrol-live-disk-v1", "mos-nodecontrol live VM disk v1\n"}

func (r Binding) Stopped(ctx context.Context, wire net.Conn, source bool, approval []byte, run func(*tls.Conn) error) error {
	return r.exchange(ctx, wire, source, stopped, approval, run)
}

// Propose authenticates the two independent placements before a disk
// transfer is authorized. The disk and live channels cannot speak it.
func (r Binding) Propose(ctx context.Context, wire net.Conn, source bool, intent []byte, run func(*tls.Conn) error) error {
	return r.exchange(ctx, wire, source, proposal, intent, run)
}

// Fence authenticates an explicit readiness exchange before the source
// denies new starts. No proposal, disk transfer or live proof suffices.
func (r Binding) Fence(ctx context.Context, wire net.Conn, source bool, intent []byte, run func(*tls.Conn) error) error {
	return r.exchange(ctx, wire, source, fence, intent, run)
}

// ProposeLive uses the locally derived intent. No live receipt, data
// channel or stopped proposal can authenticate this conversation.
func (r Binding) ProposeLive(ctx context.Context, wire net.Conn, source bool, intent [32]byte, run func(*tls.Conn) error) error {
	if intent == ([32]byte{}) {
		if wire != nil {
			_ = wire.Close()
		}
		return errChannel
	}
	return r.exchange(ctx, wire, source, liveProposal, intent[:], run)
}

func (r Binding) LiveReply(ctx context.Context, wire net.Conn, source bool, approval []byte, run func(*tls.Conn) error) error {
	return r.exchange(ctx, wire, source, liveReply, approval, run)
}

// The network worker can ask the supervisor to sign TLS handshakes and
// pairing JSON. It cannot ask for this purpose-specific signature. Bind
// both privileged processes to this TLS connection and the complete,
// independently reviewed operation before sending its contents.
func (p purpose) proof(source bool, binding []byte) []byte {
	role := "destination"
	if source {
		role = "source"
	}
	return append([]byte(p.proofPrefix+role+"\n"), binding...)
}

func (r Binding) authenticate(ctx context.Context, wire net.Conn, source bool, p purpose, approval []byte) (*tls.Conn, error) {
	local, peer := r.Source, r.Destination
	if !source {
		local, peer = peer, local
	}
	if r.Check(ctx, peer) != nil {
		return nil, errChannel
	}
	keys := federation.FileKeys{Dir: r.StateDir}
	id, err := keys.Signing()
	if err != nil || id.NodeID != local {
		return nil, errChannel
	}

	// The VM source initiates this dedicated connection. There is no public
	// listener or dial target in the transfer engine. Both roles check
	// the pinned peer and current permissions, including on reconnect.
	pin := ""
	if source {
		pin = r.Access.Fingerprint
	}
	config, err := federation.NewTLS(r.StateDir, pin)
	if err != nil {
		return nil, errChannel
	}
	config.NextProtos = []string{p.protocol}
	var c *tls.Conn
	if source {
		c = tls.Client(wire, config)
	} else {
		c = tls.Server(wire, config)
	}
	if c.HandshakeContext(ctx) != nil {
		return nil, errChannel
	}
	state := c.ConnectionState()
	if state.NegotiatedProtocol != p.protocol || state.Version != tls.VersionTLS13 ||
		state.DidResume || len(state.PeerCertificates) != 1 {
		return nil, errChannel
	}
	cert := state.PeerCertificates[0]
	key, ok := cert.PublicKey.(ed25519.PublicKey)
	hash := sha256.Sum256(key)
	if !ok || cert.Subject.CommonName != peer || hex.EncodeToString(hash[:]) != r.Access.Fingerprint {
		return nil, errChannel
	}
	binding, err := state.ExportKeyingMaterial(p.exporter, approval, 32)
	if err != nil {
		return nil, errChannel
	}
	sign := func() bool {
		message := p.proof(source, binding)
		sig, err := keys.Sign(message)
		if err != nil || !ed25519.Verify(id.PublicKey, message, sig) {
			return false
		}
		n, err := c.Write(sig)
		return err == nil && n == ed25519.SignatureSize
	}
	verify := func() bool {
		var sig [ed25519.SignatureSize]byte
		_, err := io.ReadFull(c, sig[:])
		return err == nil && ed25519.Verify(key, p.proof(!source, binding), sig[:])
	}
	if source {
		if !sign() || !verify() {
			return nil, errChannel
		}
	} else if !verify() || !sign() {
		return nil, errChannel
	}
	if r.Check(ctx, peer) != nil {
		return nil, errChannel
	}
	return c, nil
}

// A connection is consumed once, even on rejection. The caller supplies
// both a finite transfer deadline and the already-connected byte stream.
// Cancel the underlying I/O even if the remote process is silent.
func (r Binding) exchange(ctx context.Context, wire net.Conn, source bool, p purpose, approval []byte, run func(*tls.Conn) error) error {
	if wire == nil {
		return errChannel
	}
	defer wire.Close()
	deadline, bounded := ctx.Deadline()
	if run == nil || len(approval) == 0 || len(approval) > 4096 || !bounded || !deadline.After(time.Now()) {
		return errChannel
	}
	stop := context.AfterFunc(ctx, func() { _ = wire.Close() })
	defer stop()
	// A relay that returns headers but no TLS records cannot hold the
	// worker for the entire disk transfer deadline.
	join, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	start, _ := join.Deadline()
	if wire.SetDeadline(start) != nil {
		return errChannel
	}
	c, err := r.authenticate(join, wire, source, p, approval)
	if err != nil || join.Err() != nil || wire.SetDeadline(deadline) != nil || run(c) != nil || ctx.Err() != nil {
		return errChannel
	}
	return nil
}
