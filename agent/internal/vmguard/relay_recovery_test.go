package vmguard_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

func TestVMRelayInterruptedWorkersReopenFreshStreams(t *testing.T) {
	f := vmguard.NewQueueFixture(t, true)
	var accepted control.StoppedTasks
	var previous string
	for attempt, name := range []string{"interrupted", "recovered"} {
		if !t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			var bytes atomic.Int64
			var stream atomic.Value
			dashboard, source, target := relayNodes(t, f, func(node, actor string, w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
				if node == f.Order.Offer.Grant.Source && strings.HasPrefix(r.URL.Path, streamPrefix) {
					stream.Store(r.URL.Path)
					w = vmMonitor{w, func(p []byte) []byte {
						if attempt == 0 && bytes.Load()+int64(len(p)) > 360000 {
							// Let the earlier records reach the staging file before
							// stopping both workers. No scheduler assumptions.
							for end := time.Now().Add(3 * time.Second); f.Partial() < 200000 && time.Now().Before(end) && ctx.Err() == nil; {
								time.Sleep(5 * time.Millisecond)
							}
							stop()
						}
						bytes.Add(int64(len(p)))
						return p
					}}
				}
				next(w, r)
			})
			events, done := relayWorkers(t, ctx, stop, source, target)
			if attempt == 0 {
				accepted = relayConfirm(t, dashboard, f)
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					t.Fatal("no interruption")
				}
				if len(events) != 0 {
					t.Fatal("an interrupted worker recorded completion")
				}
				f.Verify(t, false)
				previous = stream.Load().(string)
				return
			}
			relayEvents(t, events, accepted, "succeeded")
			stop()
			<-done
			if bytes.Load() >= f.Order.Offer.Manifest.Length-100000 || stream.Load() == previous {
				t.Fatal("reused an old stream or discarded the valid prefix", bytes.Load())
			}
			f.Verify(t, true)
		}) {
			return
		}
	}
}

func TestVMRelayRejectsAlteredTransport(t *testing.T) {
	for _, why := range []string{"corrupt", "revoke", "unsigned", "query", "range", "redirect", "encoding", "wrong-ticket"} {
		t.Run(why, func(t *testing.T) {
			f := vmguard.NewQueueFixture(t, true)
			var changed atomic.Bool
			var sent atomic.Int64
			first := make(chan struct{})
			var second atomic.Bool
			dashboard, source, target := relayNodes(t, f, func(node, actor string, w http.ResponseWriter, r *http.Request, next http.HandlerFunc) {
				if why == "redirect" && r.URL.Path == "/v1/control/vm-ready" {
					if node == f.Order.Offer.Grant.Source {
						next(w, r)
						close(first)
						return
					}
					// Let the receiver learn the sender's ticket first. Even
					// with the reverse lookup delayed, no early GET is safe.
					select {
					case <-first:
					case <-r.Context().Done():
						return
					}
					time.Sleep(150 * time.Millisecond)
					second.Store(true)
				}
				if node == f.Order.Offer.Grant.Source && strings.HasPrefix(r.URL.Path, streamPrefix) {
					switch why {
					case "corrupt", "revoke":
						w = vmMonitor{w, func(p []byte) []byte {
							if sent.Add(int64(len(p))) > 200000 && !changed.Swap(true) {
								if why == "revoke" {
									a, err := federation.AccessFor(f.Left.StateDir, f.Order.Initiator)
									a.Allow.Workloads = false
									if err != nil || federation.SetAccess(f.Left.StateDir, a) != nil {
										t.Error("could not revoke initiator permission")
									}
									return p
								}
								p = append([]byte(nil), p...)
								p[len(p)-1] ^= 1
							}
							return p
						}}
					case "unsigned":
						r.Header.Del(control.SignatureHeader)
					case "query":
						r.URL.RawQuery = "range=0"
					case "range":
						r.Header.Set("Range", "bytes=0-10")
					case "redirect":
						if !second.Load() {
							t.Error("started the download before the second lookup")
						}
						changed.Store(true)
						http.Redirect(w, r, "/v1/control/command", http.StatusTemporaryRedirect)
						return
					case "encoding":
						w.Header().Set("Content-Encoding", "unexpected")
					case "wrong-ticket":
						r.URL.Path = streamPrefix + "invalid"
					}
					if why != "corrupt" && why != "revoke" {
						changed.Store(true)
					}
				}
				next(w, r)
			})
			ctx, stop := context.WithCancel(t.Context())
			events, done := relayWorkers(t, ctx, stop, source, target)
			accepted := relayConfirm(t, dashboard, f)
			relayEvents(t, events, accepted, "failed")
			stop()
			<-done
			if !changed.Load() {
				t.Fatal("relay was not exercised")
			}
			f.Fenced(t)
		})
	}
}
