package migration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

type participants struct {
	*livePair
	left, right LiveApproval
}

func liveMember(t *testing.T) (string, *identity.Identity) {
	t.Helper()
	dir := filepath.Join(testutil.TempDir(t), "state")
	id, _, err := identity.LoadOrCreate(dir)
	must(t, err)
	return dir, id
}

func grantLive(t *testing.T, dir string, id *identity.Identity, addr int) federation.LinkAccess {
	t.Helper()
	must(t, federation.SetPairingLock(dir, false))
	peer := federation.Peer{NodeID: id.NodeID, Fingerprint: id.Fingerprint, Endpoint: fmt.Sprintf("[fd00::%d]:4444", addr), Added: time.Now().Unix()}
	must(t, (federation.FileRegistry{Dir: dir}).Add(peer, federation.PairingWindowID(dir)))
	must(t, federation.SetPairingLock(dir, true))
	access, err := federation.AccessFor(dir, id.NodeID)
	must(t, err)
	access.Allow = federation.Permissions{Inventory: true, Workloads: true}
	must(t, federation.SetAccess(dir, access))
	access, err = federation.AccessFor(dir, id.NodeID)
	must(t, err)
	return access
}

func liveParticipants(t *testing.T, initiator string) *participants {
	t.Helper()
	left, l := liveMember(t)
	right, r := liveMember(t)
	a, b := newLedger(t), newLedger(t)
	a.Node, b.Node = l.NodeID, r.NodeID
	id := uuid.NewString()
	p := &livePair{s: testVM(t, a, id, 1), d: testVM(t, b, id, 2)}
	must(t, p.s.Adopt())
	must(t, p.s.PrepareNative(sourceProcess, diskOK))
	must(t, p.s.AdmitNative(sourceProcess, diskOK))
	var err error
	p.watching, err = p.s.WatchNative(sourceProcess)
	must(t, err)
	p.plan = LivePlan{Transaction: uuid.NewString(), Workload: id, Source: a.Node, Destination: b.Node, Epoch: 2, Review: [32]byte{1}, Layout: [32]byte{2}, Bytes: 4096}
	src := LiveApproval{StateDir: left, Request: uuid.NewString(), Initiator: a.Node, Plan: p.plan, Peer: grantLive(t, left, r, 2)}
	dst := src
	dst.StateDir, dst.Peer = right, grantLive(t, right, l, 1)
	switch initiator {
	case "source":
	case "destination":
		src.Initiator, dst.Initiator = b.Node, b.Node
	case "third":
		_, actor := liveMember(t)
		src.Initiator, dst.Initiator = actor.NodeID, actor.NodeID
		src.Controller, dst.Controller = grantLive(t, left, actor, 3), grantLive(t, right, actor, 3)
	default:
		t.Fatal("unexpected initiator")
	}
	src.Current = acceptLive(src)
	dst.Current = acceptLive(dst)
	return &participants{p, src, dst}
}

func acceptLive(a LiveApproval) func(context.Context, string, string, LivePlan) error {
	return func(ctx context.Context, request, actor string, p LivePlan) error {
		if a.Request != request || a.Initiator != actor || a.Plan != p {
			return ErrAuthority
		}
		return ctx.Err()
	}
}

type captureLive struct {
	net.Conn
	data bytes.Buffer
}

func (c *captureLive) Write(raw []byte) (int, error) {
	c.data.Write(raw)
	return c.Conn.Write(raw)
}

func deliver[T LiveReply](t *testing.T, p *participants, success bool) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	a, b := net.Pipe()
	sender, receiver := p.s, p.d
	left, right := p.left, p.right
	if !kindOf[T]().sourceSends() {
		sender, receiver = receiver, sender
		left, right = right, left
	}
	wire := &captureLive{Conn: a}
	sent := make(chan error, 1)
	go func() { sent <- SendLiveReply[T](ctx, wire, sender, left) }()
	result, err := ReceiveLiveReply[T](ctx, b, receiver, right)
	writeErr := <-sent
	if success {
		if err != nil || writeErr != nil {
			t.Fatal("delivery failed", kindOf[T](), err, writeErr)
		}
	} else {
		var empty T
		if err != ErrAuthority || writeErr != ErrAuthority || result != empty {
			t.Fatal("unsafe delivery", kindOf[T](), err, writeErr)
		}
	}
	for _, private := range []string{p.plan.Workload, p.plan.Transaction, p.left.Request, p.left.Peer.Review, p.offer.offered.Session, p.slot.r.Slot, p.grant.granted.Decision} {
		if private != "" && bytes.Contains(wire.data.Bytes(), []byte(private)) {
			t.Fatal("handover details in relay")
		}
	}
	return result
}

func TestLiveReplyRoundTrip(t *testing.T) {
	for _, who := range []string{"source", "destination", "third"} {
		t.Run(who, func(t *testing.T) {
			p := liveParticipants(t, who)
			var err error
			p.offer, err = p.watching.OfferLive(p.plan, diskOK)
			must(t, err)
			offered := deliver[LiveOffer](t, p, true)
			p.slot, err = p.d.ReserveLive(p.plan.Source, offered, p.plan, diskOK)
			must(t, err)
			if deliver[LiveOffer](t, p, true) != offered {
				t.Fatal("lost offer changed")
			}
			slot := deliver[LiveSlot](t, p, true)
			if slot != p.slot {
				t.Fatal("slot substitution")
			}
			must(t, p.s.StartLiveCopy(p.plan.Destination, slot, diskOK, func(s LiveStream) error { p.stream = s; return nil }))
			deliver[LiveOffer](t, p, false)
			deliver[LiveSlot](t, p, false)
			// The native transfer itself remains simulated.
			must(t, p.d.AdmitIncoming(p.plan.Source, p.stream, receiverProcess, diskOK))
			p.pauseTarget(t)
			paused := deliver[LivePause](t, p, true)
			if paused != p.pause {
				t.Fatal("pause substitution")
			}
			_, err = p.s.RelinquishLive(p.plan.Destination, paused, checkpoint, diskOK)
			denied(t, err)
			must(t, p.watching.RecordExit(diskOK))
			p.grant, err = p.s.RelinquishLive(p.plan.Destination, paused, checkpoint, diskOK)
			must(t, err)
			grant := deliver[LiveGrant](t, p, true)
			must(t, p.d.AcceptLive(p.plan.Source, grant, receiverProcess, diskOK))
			if deliver[LiveGrant](t, p, true) != grant {
				t.Fatal("grant changed")
			}
			deliver[LivePause](t, p, false)
			resume := 0
			must(t, p.d.ResumeLive(grant, receiverProcess, diskOK, func() error { resume++; return nil }))
			deliver[LiveGrant](t, p, false)
			p.running, err = p.d.VerifyLiveRunning(grant, receiverProcess, diskOK)
			must(t, err)
			running := deliver[LiveRunning](t, p, true)
			if running != p.running || resume != 1 {
				t.Fatal("resume mismatch")
			}
			must(t, p.s.ConfirmLive(p.plan.Destination, running))
			must(t, p.s.ConfirmLive(p.plan.Destination, deliver[LiveRunning](t, p, true)))
			deliver[LiveGrant](t, p, false)
			refuseVMStart(t, p.s)
			refuseVMStart(t, p.d)
			for _, item := range []any{p.left, p.right, grant, p.slot, paused, running} {
				raw, err := json.Marshal(item)
				must(t, err)
				if string(raw) != "{}" || strings.Contains(fmt.Sprintf("%v %#v", item, item), p.plan.Workload) {
					t.Fatal("private live authority escaped")
				}
			}
		})
	}
}

func TestLiveReplyReferenceMatchesOnlyOneMessage(t *testing.T) {
	x := runningPair(t)
	p := proposalFor(x.plan)
	refs := map[string]bool{}
	check := func(ref string, from bool, err error, want bool) {
		t.Helper()
		if err != nil || len(ref) != 64 || from != want || refs[ref] {
			t.Fatal("shared or misdirected reference")
		}
		refs[ref] = true
	}
	s, d, e := LiveReplyReference[LiveOffer](p, x.plan)
	check(s, d, e, true)
	s, d, e = LiveReplyReference[LiveSlot](p, x.plan)
	check(s, d, e, false)
	s, d, e = LiveReplyReference[LivePause](p, x.plan)
	check(s, d, e, false)
	s, d, e = LiveReplyReference[LiveGrant](p, x.plan)
	check(s, d, e, true)
	s, d, e = LiveReplyReference[LiveRunning](p, x.plan)
	check(s, d, e, false)
	s, d, e = LiveReplyReference[LiveCancellation](p, x.plan)
	check(s, d, e, false)
	p.Request = uuid.NewString()
	s, d, e = LiveReplyReference[LiveOffer](p, x.plan)
	check(s, d, e, true)
	p.Initiator = uuid.NewString()
	s, d, e = LiveReplyReference[LiveOffer](p, x.plan)
	check(s, d, e, true)
	x.plan.Review[0]++
	s, d, e = LiveReplyReference[LiveOffer](p, x.plan)
	check(s, d, e, true)
	bad := x.plan
	bad.Bytes *= 2
	if s, _, err := LiveReplyReference[LiveOffer](p, bad); err == nil || s != "" {
		t.Fatal("changed intent")
	}
	if s, _, err := LiveReplyReference[LiveOffer](p, p.Intent); err == nil || s != "" {
		t.Fatal("unreviewed intent")
	}
}
