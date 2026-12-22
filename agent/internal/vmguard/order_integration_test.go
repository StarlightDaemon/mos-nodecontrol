package vmguard_test

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

type signedRelay func(node string, next http.Handler) http.Handler

func signedDashboard(t *testing.T, f vmguard.QueueFixture, source, target *control.Service, relay signedRelay) *control.Service {
	t.Helper()
	c := source
	if f.Controller != nil {
		c = &control.Service{Config: f.Controller, NodeID: func() string { return f.Order.Initiator }, Write: queueAccount(t)}
	}
	sockets := map[string]string{}
	for _, s := range []*control.Service{source, target} {
		if s == c {
			continue
		}
		id := s.NodeID()
		overview := federation.NewOverview(s.Config.StateDir, func() health.Report { return health.Report{NodeID: &id} })
		overview.Control = s.Peer
		handler := overview.PeerHandler()
		if relay != nil {
			handler = relay(id, handler)
		}
		cert, err := federation.NewTLS(s.Config.StateDir, "")
		require(t, err)
		path := filepath.Join(testutil.RunDir(t), "peer")
		listener, err := net.Listen("unix", path)
		require(t, err)
		server := &http.Server{Handler: handler}
		done := make(chan struct{})
		go func() { defer close(done); _ = server.Serve(tls.NewListener(listener, cert)) }()
		t.Cleanup(func() { server.Close(); listener.Close(); <-done })
		sockets[id] = path
	}
	peers, err := federation.Peers(c.Config.StateDir)
	require(t, err)
	routes := map[string]string{}
	for _, p := range peers {
		if path, ok := sockets[p.NodeID]; ok {
			routes[p.Endpoint] = path
		}
	}
	c.Federation = federation.NewOverview(c.Config.StateDir, func() health.Report { return health.Report{NodeID: &f.Order.Initiator} })
	c.Federation.UseDialer(func(ctx context.Context, _, endpoint string) (net.Conn, error) {
		path, ok := routes[endpoint]
		if !ok {
			return nil, errors.New("no test socket")
		}
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	})
	return c
}
