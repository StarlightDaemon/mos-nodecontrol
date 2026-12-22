package vmguard

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmchannel"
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

func (r stoppedChannel) binding() vmchannel.Binding {
	g := r.Offer.Grant
	return vmchannel.Binding{StateDir: r.StateDir, Source: g.Source, Destination: g.Destination, Access: r.Access,
		Current: func(ctx context.Context) error {
			if r.order == ([32]byte{}) || r.Current == nil {
				return ErrTransfer
			}
			return r.Current(ctx, r.Offer)
		}}
}

func (r stoppedChannel) check(ctx context.Context, peer string) error {
	if r.binding().Check(ctx, peer) != nil {
		return ErrTransfer
	}
	return nil
}

func (r stoppedChannel) exchange(ctx context.Context, wire net.Conn, source bool, run func(*tls.Conn) error) error {
	offer, err := json.Marshal(struct {
		Offer DiskOffer
		Order [32]byte
	}{r.Offer, r.order})
	if err != nil {
		if wire != nil {
			_ = wire.Close()
		}
		return ErrTransfer
	}
	if r.binding().Stopped(ctx, wire, source, offer, run) != nil {
		return ErrTransfer
	}
	return nil
}
