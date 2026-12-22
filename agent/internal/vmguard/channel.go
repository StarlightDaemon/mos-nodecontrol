package vmguard

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// stoppedChannel is local authorization, never decoded from a peer. Current
// must recheck the local administrator's saved decision, workload controls
// and placement. Permission to manage a link alone cannot authorize copying.
type stoppedChannel struct {
	StateDir string                                 `json:"-"`
	Access   federation.LinkAccess                  `json:"-"`
	Offer    DiskOffer                              `json:"-"`
	Current  func(context.Context, DiskOffer) error `json:"-"`
	order    [32]byte
}

func (stoppedChannel) String() string     { return "[private stopped VM review]" }
func (r stoppedChannel) GoString() string { return r.String() }

func (r stoppedChannel) matches(intent migration.Grant) bool {
	g := r.Offer.Grant
	g.Digest = ""
	return g == intent && intent.ValidVMIntent() && r.Offer.Manifest.Length > 0 && r.Offer.Grant.Digest != ""
}

func (r stoppedChannel) check(ctx context.Context, peer string) error {
	if ctx.Err() != nil || r.order == ([32]byte{}) || r.Current == nil || r.StateDir == "" || r.Access.NodeID != peer ||
		r.Access.Review == "" || !r.Access.Allow.Workloads || r.Current(ctx, r.Offer) != nil {
		return ErrTransfer
	}
	access, err := federation.AccessFor(r.StateDir, peer)
	if err != nil || access != r.Access || ctx.Err() != nil {
		return ErrTransfer
	}
	return nil
}

const stoppedProtocol = "mos-nodecontrol-stopped-vm/2"

// The network worker can ask the supervisor to sign TLS handshakes and
// pairing JSON. It cannot ask for this purpose-specific signature. Bind
// both privileged processes to this TLS connection and the complete,
// independently reviewed offer before revealing a byte of the disk.
func stoppedProof(source bool, binding []byte) []byte {
	role := "destination"
	if source {
		role = "source"
	}
	return append([]byte("mos-nodecontrol stopped VM approval v2\n"+role+"\n"), binding...)
}

func (r stoppedChannel) authenticate(ctx context.Context, wire net.Conn, source bool) (*tls.Conn, error) {
	local, peer := r.Offer.Grant.Source, r.Offer.Grant.Destination
	if !source {
		local, peer = peer, local
	}
	if r.check(ctx, peer) != nil {
		return nil, ErrTransfer
	}
	keys := federation.FileKeys{Dir: r.StateDir}
	id, err := keys.Signing()
	if err != nil || id.NodeID != local {
		return nil, ErrTransfer
	}

	// The sender initiates this dedicated connection. There is no public
	// listener or dial target in the transfer engine. Both roles check
	// the pinned peer and current permissions, including on reconnect.
	pin := ""
	if source {
		pin = r.Access.Fingerprint
	}
	config, err := federation.NewTLS(r.StateDir, pin)
	if err != nil {
		return nil, ErrTransfer
	}
	config.NextProtos = []string{stoppedProtocol}
	var c *tls.Conn
	if source {
		c = tls.Client(wire, config)
	} else {
		c = tls.Server(wire, config)
	}
	if c.HandshakeContext(ctx) != nil {
		return nil, ErrTransfer
	}
	state := c.ConnectionState()
	if state.NegotiatedProtocol != stoppedProtocol || state.Version != tls.VersionTLS13 ||
		state.DidResume || len(state.PeerCertificates) != 1 {
		return nil, ErrTransfer
	}
	cert := state.PeerCertificates[0]
	key, ok := cert.PublicKey.(ed25519.PublicKey)
	hash := sha256.Sum256(key)
	if !ok || cert.Subject.CommonName != peer || hex.EncodeToString(hash[:]) != r.Access.Fingerprint {
		return nil, ErrTransfer
	}
	offer, err := json.Marshal(struct {
		Offer DiskOffer
		Order [32]byte
	}{r.Offer, r.order})
	if err != nil {
		return nil, ErrTransfer
	}
	binding, err := state.ExportKeyingMaterial("EXPORTER-mos-nodecontrol-stopped-vm-v2", offer, 32)
	if err != nil {
		return nil, ErrTransfer
	}
	sign := func() bool {
		message := stoppedProof(source, binding)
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
		return err == nil && ed25519.Verify(key, stoppedProof(!source, binding), sig[:])
	}
	if source {
		if !sign() || !verify() {
			return nil, ErrTransfer
		}
	} else if !verify() || !sign() {
		return nil, ErrTransfer
	}
	if r.check(ctx, peer) != nil {
		return nil, ErrTransfer
	}
	return c, nil
}

// A connection is consumed once, even on rejection. The caller supplies
// both a finite transfer deadline and the already-connected byte stream.
// Cancel the underlying I/O even if the remote process is silent.
func (r stoppedChannel) exchange(ctx context.Context, wire net.Conn, source bool, run func(*tls.Conn) error) error {
	if wire == nil {
		return ErrTransfer
	}
	defer wire.Close()
	deadline, bounded := ctx.Deadline()
	if !bounded || !deadline.After(time.Now()) {
		return ErrTransfer
	}
	stop := context.AfterFunc(ctx, func() { _ = wire.Close() })
	defer stop()
	// A relay that returns headers but no TLS records cannot hold the
	// worker for the entire disk transfer deadline.
	join, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	start, _ := join.Deadline()
	if wire.SetDeadline(start) != nil {
		return ErrTransfer
	}
	c, err := r.authenticate(join, wire, source)
	if err != nil || join.Err() != nil || wire.SetDeadline(deadline) != nil || run(c) != nil || ctx.Err() != nil {
		return ErrTransfer
	}
	return nil
}
