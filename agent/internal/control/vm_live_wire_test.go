package control

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmchannel"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"github.com/google/uuid"
)

type liveTestPeers struct {
	a, b        testPeer
	order       migration.LiveOrder
	plan        migration.LivePlan
	src, dst    migration.VMGuard
	left, right migration.LiveApproval
}

func liveRelayPeers(t *testing.T) *liveTestPeers {
	t.Helper()
	x := &liveTestPeers{a: newPeer(t, 1), b: newPeer(t, 2)}
	link(t, x.a, x.b)
	routeAll(x.a, x.b)
	routeAll(x.b, x.a)
	for _, s := range []*Service{x.a.s, x.b.s} {
		s.liveVM = &livePlatform{relay: true}
	}
	p := migration.LiveProposal{Request: uuid.NewString(), Initiator: x.a.id.NodeID, Intent: migration.LivePlan{
		Source: x.a.id.NodeID, Destination: x.b.id.NodeID, Workload: uuid.NewString(), Transaction: uuid.NewString(), Layout: [32]byte{19}, Epoch: 2, Bytes: 4096}}
	x.order = migration.LiveOrder{Proposal: p, From: [32]byte{1}, To: [32]byte{2}}
	var err error
	x.plan, err = x.order.Plan()
	must(t, err)
	bind := func(a, b testPeer, key byte) (migration.VMGuard, migration.LiveApproval) {
		t.Helper()
		ledger := migration.Ledger{Node: a.id.NodeID, Dir: filepath.Join(testutil.TempDir(t), "authority")}
		must(t, os.Mkdir(ledger.Dir, 0700))
		guard, err := ledger.BindVM(x.plan.Workload, [32]byte{key})
		must(t, err)
		peer, err := federation.AccessFor(a.s.Config.StateDir, b.id.NodeID)
		must(t, err)
		return guard, migration.LiveApproval{StateDir: a.s.Config.StateDir, Request: p.Request, Initiator: p.Initiator, Plan: x.plan, Peer: peer,
			Current: func(ctx context.Context, req, actor string, actual migration.LivePlan) error {
				if req != p.Request || actor != p.Initiator || actual != x.plan {
					return migration.ErrAuthority
				}
				return ctx.Err()
			}}
	}
	x.src, x.left = bind(x.a, x.b, 4)
	x.dst, x.right = bind(x.b, x.a, 5)
	must(t, x.src.Adopt())
	must(t, x.src.PrepareNative([32]byte{6}, liveReady))
	must(t, x.src.AdmitNative([32]byte{6}, liveReady))
	return x
}

func liveReady() error { return nil }

func TestLiveVMWireSignedDownloads(t *testing.T) {
	x := liveRelayPeers(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	watch, err := x.src.WatchNative([32]byte{6})
	must(t, err)
	offer, err := watch.OfferLive(x.plan, liveReady)
	must(t, err)
	current := func(now context.Context) error { return now.Err() }
	open := func(s *Service) vmguard.LiveConnector {
		return s.liveConnector(ctx, x.order.Proposal, current)
	}
	ref, from, err := migration.LiveReplyReference[migration.LiveOffer](x.order.Proposal, x.plan)
	if err != nil || !from || !hexID.MatchString(ref) {
		t.Fatal("bad offer reference")
	}
	done := make(chan error, 1)
	go func() {
		c, err := open(x.a.s)(ctx, ref)
		if err == nil {
			err = migration.SendLiveReply[migration.LiveOffer](ctx, c, x.src, x.left)
		}
		done <- err
	}()
	c, err := open(x.b.s)(ctx, ref)
	if err != nil {
		cancel()
		t.Fatalf("receiver join %v, sender %v", err, <-done)
	}
	received, err := migration.ReceiveLiveReply[migration.LiveOffer](ctx, c, x.dst, x.right)
	sent := <-done
	must(t, err)
	must(t, sent)
	if received != offer {
		t.Fatal("offer changed during transfer")
	}
	slot, err := x.dst.ReserveLive(x.plan.Source, received, x.plan, liveReady)
	must(t, err)
	back, sourceSends, err := migration.LiveReplyReference[migration.LiveSlot](x.order.Proposal, x.plan)
	if err != nil || sourceSends || !hexID.MatchString(back) || ref == back {
		t.Fatal("bad slot reference")
	}
	go func() {
		c, err := open(x.b.s)(ctx, back)
		if err == nil {
			err = migration.SendLiveReply[migration.LiveSlot](ctx, c, x.dst, x.right)
		}
		done <- err
	}()
	c, err = open(x.a.s)(ctx, back)
	if err != nil {
		cancel()
		t.Fatalf("source join %v, destination %v", err, <-done)
	}
	got, err := migration.ReceiveLiveReply[migration.LiveSlot](ctx, c, x.src, x.left)
	sent = <-done
	must(t, err)
	must(t, sent)
	if got != slot {
		t.Fatal("slot changed during transfer")
	}
	state, err := x.src.RecoverLive(x.plan)
	must(t, err)
	if state.DispatchRecorded || state.Offer != offer {
		t.Fatal("transport triggered a dispatch")
	}
}

func TestLiveVMWireAuthorityBeforeAndAfterJoin(t *testing.T) {
	for _, mode := range []string{"worker", "parent", "context", "withdrawn", "ref", "missing", "endpoint", "without-deadline", "stopped-only", "lost-after-join", "cancelled-during-join", "replaced-host", "link"} {
		t.Run(mode, func(t *testing.T) {
			x := liveRelayPeers(t)
			s := x.a.s
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			parent, stop := context.WithCancel(ctx)
			defer stop()
			var checks atomic.Int32
			current := func(now context.Context) error {
				n := checks.Add(1)
				if mode == "replaced-host" && n == 1 {
					s.liveVM = &livePlatform{relay: true}
				}
				if mode == "lost-after-join" && n == 2 || mode == "withdrawn" {
					return tasks.ErrLiveVM
				}
				if mode == "cancelled-during-join" && n == 2 {
					stop()
				}
				return now.Err()
			}
			p := x.order.Proposal
			if mode == "endpoint" {
				p.Intent.Source = uuid.NewString()
			}
			if mode == "stopped-only" {
				s.StoppedVM = &StoppedPlatform{Relay: true}
				s.liveVM = nil
				if !s.relayEnabled(vmStoppedRelay) {
					t.Fatal("missing stopped relay")
				}
			}
			if mode == "worker" {
				parent = context.WithValue(parent, initiatingPeerKey{}, x.b.id.NodeID)
			}
			if mode == "missing" {
				current = nil
			}
			dial := s.liveConnector(parent, p, current)
			switch mode {
			case "worker", "missing", "stopped-only", "endpoint":
				if dial != nil {
					t.Fatal("invalid worker acquired a connector")
				}
				return
			}
			if dial == nil || s.relayEnabled(vmStoppedRelay) {
				t.Fatal("missing or mixed relay")
			}
			ref := strings.Repeat("e", 64)
			call := ctx
			switch mode {
			case "context":
				call = context.WithValue(ctx, callerAccessKey{}, x.left.Peer)
			case "parent":
				stop()
			case "without-deadline":
				call = context.WithoutCancel(ctx)
			case "ref":
				ref = "unreviewed"
			case "link":
				allowLink(t, x.a, x.b, federation.Permissions{Inventory: true})
			}
			join := mode == "lost-after-join" || mode == "cancelled-during-join"
			remote := make(chan net.Conn, 1)
			if join {
				go func() { conn, _ := x.b.s.openLiveVMStream(ctx, x.plan.Source, x.plan.Destination, ref); remote <- conn }()
			}
			conn, err := dial(call, ref)
			if conn != nil {
				conn.Close()
				t.Fatal("released unauthorized stream")
			}
			if err != tasks.ErrLiveVM {
				t.Fatal("wrong refusal")
			}
			if join {
				if c := <-remote; c != nil {
					c.Close()
				}
				if checks.Load() != 2 || ctx.Err() != nil {
					t.Fatal("missed after-join check")
				}
			}
			s.vmWire.mu.Lock()
			defer s.vmWire.mu.Unlock()
			if s.vmWire.active != nil || len(s.vmWire.waiting) != 0 {
				t.Fatal("retained refused relay")
			}
		})
	}
}

func TestLiveVMWireReadyExactSignedAnswer(t *testing.T) {
	for _, version := range []int{vmStoppedRelay, vmLiveRelay} {
		want := vmHello{Version: version, Reference: strings.Repeat("f", 64)}
		answer := want
		answer.Ticket = uuid.NewString()
		raw, err := json.Marshal(answer)
		must(t, err)
		msg := string(raw)
		for _, s := range []string{msg, msg + "\n"} {
			var got vmHello
			must(t, decodeVMReady([]byte(s), want, &got))
			if got != answer {
				t.Fatal("changed response")
			}
		}
		for _, s := range []string{
			msg + "{}", msg + "\n\n", " " + msg, msg + "]", msg[:len(msg)-1],
			strings.Replace(msg, "{", `{"version":1,`, 1),
			strings.Replace(msg, "{", `{"extra":0,`, 1),
			strings.Replace(msg, "ticket", "Ticket", 1),
			strings.Replace(msg, want.Reference, strings.Repeat("a", 64), 1),
			strings.Replace(msg, answer.Ticket, "", 1),
			strings.Replace(msg, answer.Ticket, uuid.Nil.String(), 1),
			msg + strings.Repeat(" ", vmHelloLimit),
		} {
			var got vmHello
			if decodeVMReady([]byte(s), want, &got) == nil || got != (vmHello{}) {
				t.Fatal("released ambiguous ticket")
			}
		}
		other := want
		other.Version = 3 - version
		var got vmHello
		if decodeVMReady(raw, other, &got) == nil || decodeVMReady(raw, answer, &got) == nil || decodeVMReady(raw, want, (*vmHello)(nil)) == nil || got != (vmHello{}) {
			t.Fatal("wrong request")
		}
	}
}

func TestLiveVMWireStoppedProtocolAndCrossedModes(t *testing.T) {
	for _, mode := range []string{"stopped", "both-enabled", "crossed", "missing-live", "missing-stopped"} {
		t.Run(mode, func(t *testing.T) {
			x := liveRelayPeers(t)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			for _, s := range []*Service{x.a.s, x.b.s} {
				s.StoppedVM = &StoppedPlatform{Relay: true}
				if mode == "stopped" {
					s.liveVM = nil
				}
			}
			if mode == "missing-stopped" {
				x.b.s.StoppedVM = nil
			}
			if mode == "missing-live" {
				x.b.s.liveVM = nil
			}
			ref := strings.Repeat("a", 64)
			call := func(s *Service, a migration.LiveApproval, source bool) error {
				live := mode == "missing-live" || mode == "crossed" && source
				var c net.Conn
				var err error
				if live {
					c, err = s.openLiveVMStream(ctx, x.plan.Source, x.plan.Destination, ref)
				} else {
					c, err = s.openVMStream(ctx, x.plan.Source, x.plan.Destination, ref, vmProposalLimit, vmProposalLimit)
				}
				if err != nil {
					return err
				}
				defer c.Close()
				if mode != "stopped" && mode != "both-enabled" {
					return nil
				}
				b := vmchannel.Binding{StateDir: a.StateDir, Source: x.plan.Source, Destination: x.plan.Destination, Access: a.Peer, Current: func(now context.Context) error { return now.Err() }}
				return b.Stopped(ctx, c, source, []byte("stopped approval"), func(w *tls.Conn) error {
					write := func(v byte) error { _, err := w.Write([]byte{v}); return err }
					read := func(v byte) error {
						var b [1]byte
						if _, err := io.ReadFull(w, b[:]); err != nil || b[0] != v {
							return tasks.ErrVMTask
						}
						return nil
					}
					if source {
						if err := write(5); err != nil {
							return err
						}
						return read(9)
					}
					if err := read(5); err != nil {
						return err
					}
					return write(9)
				})
			}
			reply := make(chan error, 1)
			go func() { reply <- call(x.a.s, x.left, true) }()
			right := call(x.b.s, x.right, false)
			left := <-reply
			if mode == "stopped" || mode == "both-enabled" {
				must(t, left)
				must(t, right)
			} else if left == nil || right == nil || ctx.Err() != nil {
				t.Fatal("crossed or missing modes were not rejected immediately", left, right)
			}
		})
	}
}
