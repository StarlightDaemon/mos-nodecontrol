package vmguard

import (
	"context"
	"encoding/hex"
	"net"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

func TestLiveJoinAcrossMembers(t *testing.T) {
	for _, who := range []string{"source", "destination", "dashboard"} {
		t.Run(who, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			m := liveGroup(t, who)
			a, b := m.pair(t, ctx)
			left, right := net.Pipe()
			defer left.Close()
			defer right.Close()
			var sent, received string
			open := func(ref *string, wire net.Conn) LiveConnector {
				return func(now context.Context, s string) (net.Conn, error) {
					*ref = s
					return wire, now.Err()
				}
			}
			var remote migration.LiveOrder
			done := make(chan error, 1)
			go func() { var err error; remote, err = b.JoinLive(ctx, open(&received, right)); done <- err }()
			local, err := a.JoinLive(ctx, open(&sent, left))
			other := <-done
			must(t, err)
			must(t, other)
			p, err := local.Plan()
			must(t, err)
			if local.Proposal != m.p || local != remote || sent != received || a.agreed.Load() == nil || b.agreed.Load() == nil {
				t.Fatal("lost or mismatched agreement")
			}
			id, err := hex.DecodeString(sent)
			must(t, err)
			digest, err := m.p.Digest()
			must(t, err)
			offer, _, err := migration.LiveReplyReference[migration.LiveOffer](m.p, p)
			must(t, err)
			if len(id) != 32 || sent == hex.EncodeToString(digest[:]) || sent == offer || sent == hex.EncodeToString(p.Review[:]) {
				t.Fatal("invalid review reference")
			}
			reject := func(context.Context, string) (net.Conn, error) { t.Fatal("connector reused"); return nil, ErrTransfer }
			if _, err := a.JoinLive(ctx, reject); err == nil {
				t.Fatal("reused review")
			}
			if _, err := b.JoinLive(ctx, reject); err == nil {
				t.Fatal("reused review")
			}
		})
	}
}

func TestLiveJoinClosesFailedRequests(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	m := liveGroup(t, "source")
	for _, mode := range []string{"unbounded", "cancelled", "without-connector", "error-with-stream", "lost-during-join", "no-stream", "failed-and-retried", "concurrent"} {
		t.Run(mode, func(t *testing.T) {
			a, _ := m.pair(t, ctx)
			left, right := net.Pipe()
			defer left.Close()
			defer right.Close()
			now, stop := context.WithCancel(ctx)
			defer stop()
			count := 0
			reject := func(context.Context, string) (net.Conn, error) {
				t.Fatal("a second request reached the connector")
				return nil, ErrTransfer
			}
			var connect LiveConnector = func(c context.Context, ref string) (net.Conn, error) {
				count++
				switch mode {
				case "error-with-stream":
					return left, ErrTransfer
				case "lost-during-join":
					stop()
					return left, nil
				case "no-stream":
					return nil, nil
				case "failed-and-retried":
					return nil, ErrTransfer
				case "concurrent":
					if _, err := a.JoinLive(c, reject); err == nil {
						t.Fatal("duplicate join")
					}
					return nil, ErrTransfer
				}
				t.Fatal("invalid request reached the connector")
				return nil, ErrTransfer
			}
			switch mode {
			case "unbounded":
				now = context.WithoutCancel(ctx)
			case "cancelled":
				stop()
			case "without-connector":
				connect = nil
			}
			o, err := a.JoinLive(now, connect)
			if err != ErrTransfer || o != (migration.LiveOrder{}) || a.agreed.Load() != nil {
				t.Fatal("unverified review")
			}
			if mode == "error-with-stream" || mode == "lost-during-join" {
				if right.SetReadDeadline(time.Now().Add(time.Second)) == nil {
					var b [1]byte
					if n, err := right.Read(b[:]); n != 0 || err == nil {
						t.Fatal("retained or wrote to refused stream")
					} else if e, ok := err.(net.Error); ok && e.Timeout() {
						t.Fatal("stream left open")
					}
				}
			}
			if count != 0 {
				if count != 1 {
					t.Fatal("repeated join")
				}
				if _, err := a.JoinLive(ctx, reject); err == nil {
					t.Fatal("failed request was reusable")
				}
			}
		})
	}
}
