package vmguard_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

const streamPrefix = "/v1/control/vm-wire/"

type vmMonitor struct {
	http.ResponseWriter
	transform func([]byte) []byte
}

func (m vmMonitor) Unwrap() http.ResponseWriter { return m.ResponseWriter }
func (m vmMonitor) Write(p []byte) (int, error) {
	return m.ResponseWriter.Write(m.transform(p))
}

func relayConfirm(t *testing.T, dashboard *control.Service, f vmguard.QueueFixture) control.StoppedTasks {
	t.Helper()
	review, err := dashboard.ReviewStoppedPlan(t.Context(), control.StoppedPlanFor(f.Order))
	require(t, err)
	accepted, err := dashboard.ConfirmStoppedPlan(t.Context(), review)
	require(t, err)
	return accepted
}

func TestVMRelayThroughBothNetworkWorkers(t *testing.T) {
	for _, role := range []string{"source", "destination", "third"} {
		t.Run(role, func(t *testing.T) {
			var f vmguard.QueueFixture
			if role == "destination" {
				f = vmguard.NewReceivingFixture(t)
			} else {
				f = vmguard.NewQueueFixture(t, role == "third")
			}
			g := f.Order.Offer.Grant
			var forward, reverse, streams, joins atomic.Int64
			var exposed atomic.Bool
			dashboard, source, target := relayNodes(t, f, func(node, actor string, w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
				switch {
				case r.URL.Path == "/v1/control/vm-ready":
					joins.Add(1)
				case strings.HasPrefix(r.URL.Path, streamPrefix):
					streams.Add(1)
					count := &forward
					if node == g.Destination {
						count = &reverse
					}
					if r.Method != "GET" || r.Header.Get(control.SignatureHeader) == "" || r.URL.RawQuery != "" ||
						!(node == g.Source && actor == g.Destination || node == g.Destination && actor == g.Source) {
						exposed.Store(true)
					}
					w = vmMonitor{w, func(p []byte) []byte {
						count.Add(int64(len(p)))
						for _, private := range []string{g.Digest, g.Transaction, g.Workload, f.Order.Offer.Manifest.SHA256, strings.Repeat("\x00", 128)} {
							if bytes.Contains(p, []byte(private)) || strings.Contains(r.URL.Path, private) {
								exposed.Store(true)
							}
						}
						return p
					}}
				}
				next(w, r)
			})
			ctx, stop := context.WithCancel(t.Context())
			events, done := relayWorkers(t, ctx, stop, source, target)
			accepted := relayConfirm(t, dashboard, f)
			relayEvents(t, events, accepted, "succeeded")
			stop()
			<-done
			if joins.Load() != 2 || streams.Load() != 2 || forward.Load() < f.Order.Offer.Manifest.Length ||
				reverse.Load() <= 0 || reverse.Load() >= 1<<20 || exposed.Load() {
				t.Fatal("unexpected relay observations", joins.Load(), streams.Load(), forward.Load(), reverse.Load(), exposed.Load())
			}
			f.Verify(t, true)
		})
	}
}
