package vmguard_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/privsep"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

// Exercise both real proxies and the descriptor-passing links in one
// process. All external dialing is replaced with local Unix sockets.
type relayRemote struct {
	client *http.Client
}

func (m relayRemote) Client(id string) (*http.Client, string, error) {
	return m.client, "http://network/peer/" + id + "/", nil
}
func (m relayRemote) Pair(context.Context, federation.PairAction) (any, error) {
	return nil, errors.New("no pairing")
}

func relayLink(t *testing.T, srv *http.Server) *privsep.Link {
	t.Helper()
	a, b, err := privsep.NewPair()
	require(t, err)
	client, err := privsep.NewLink(a)
	require(t, err)
	listener, err := privsep.NewLink(b)
	require(t, err)
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(listener) }()
	t.Cleanup(func() { srv.Close(); client.Close(); listener.Close(); <-done })
	return client
}

type relayFilter func(node, actor string, w http.ResponseWriter, r *http.Request, forward http.HandlerFunc)

func relayNodes(t *testing.T, f vmguard.QueueFixture, filter relayFilter) (dashboard, source, target *control.Service) {
	t.Helper()
	source = queueNode(t, f, true, nil)
	target = queueNode(t, f, false, nil)
	nodes := []*control.Service{source, target}
	dashboard = source
	if f.Order.Initiator == target.NodeID() {
		dashboard = target
	}
	if f.Controller != nil {
		dashboard = &control.Service{Config: f.Controller, NodeID: func() string { return f.Order.Initiator }, Write: queueAccount(t)}
		nodes = append(nodes, dashboard)
	}
	sockets := map[string]string{}
	for i := range nodes {
		sockets[fmt.Sprintf("[fd00::%d]:4444", i+1)] = filepath.Join(testutil.RunDir(t), "peer")
	}
	for i, s := range nodes {
		if s.StoppedVM != nil {
			s.StoppedVM.Relay, s.StoppedVM.Connect = true, nil
		}
		self := s.NodeID()
		mirror := filepath.Join(testutil.TempDir(t), "mirror")
		require(t, privsep.PrepareMirror(mirror, nil))
		h := &privsep.Helper{StateDir: s.Config.StateDir, MirrorDir: mirror, Control: s.Peer,
			Facts: func() privsep.Facts { return privsep.Facts{NodeID: self, Status: "ok"} }}
		require(t, h.Seed())
		client := privsep.NewClient(relayLink(t, h.Server()))
		view := federation.NewOverview(mirror, client.Report)
		view.Keys, view.Registry = client, client
		view.Control = func(actor string, w http.ResponseWriter, r *http.Request) {
			if filter == nil {
				client.Control(actor, w, r)
				return
			}
			filter(self, actor, w, r, func(w http.ResponseWriter, r *http.Request) { client.Control(actor, w, r) })
		}
		view.UseDialer(func(ctx context.Context, _, addr string) (net.Conn, error) {
			path, ok := sockets[addr]
			if !ok {
				return nil, errors.New("no such Unix socket")
			}
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		})
		mux := http.NewServeMux()
		privsep.RegisterOutbound(mux, view)
		s.Network = relayRemote{relayLink(t, &http.Server{Handler: mux}).Client()}
		addr := fmt.Sprintf("[fd00::%d]:4444", i+1)
		listener, err := net.Listen("unix", sockets[addr])
		require(t, err)
		view.Listen = func(string) (net.Listener, error) { return listener, nil }
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- view.ServePeers(ctx, addr) }()
		t.Cleanup(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error("peer listener", err)
			}
			listener.Close()
		})
	}
	return dashboard, source, target
}

func relayWorkers(t *testing.T, ctx context.Context, stop context.CancelFunc, nodes ...*control.Service) (<-chan string, <-chan struct{}) {
	t.Helper()
	var group sync.WaitGroup
	events := make(chan string, 4)
	for _, s := range nodes {
		s.Jobs.Notify = func(_ context.Context, id, op, state string) { events <- id + " " + state }
		group.Add(1)
		go func() { defer group.Done(); s.Jobs.Run(ctx) }()
	}
	done := make(chan struct{})
	go func() { group.Wait(); close(done) }()
	t.Cleanup(func() { stop(); <-done })
	for _, s := range nodes {
		await(t, func() bool { _, err := s.Jobs.Busy(); return err == nil })
	}
	return events, done
}

func relayEvents(t *testing.T, events <-chan string, accepted control.StoppedTasks, state string) {
	t.Helper()
	seen := map[string]bool{}
	for range 2 {
		select {
		case e := <-events:
			seen[e] = true
		case <-time.After(12 * time.Second):
			t.Fatal("relay did not complete", seen)
		}
	}
	if !seen[accepted.Source+" "+state] || !seen[accepted.Destination+" "+state] {
		t.Fatal("unexpected task outcomes", seen)
	}
}
