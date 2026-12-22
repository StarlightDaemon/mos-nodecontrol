package vmguard_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/control"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
)

type mockMOS string

func (m mockMOS) RoundTrip(r *http.Request) (*http.Response, error) {
	status := http.StatusForbidden
	if r.Header.Get("Authorization") == "Bearer "+string(m) && r.Method == http.MethodGet {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("[]"))}, nil
}

type countedWire struct {
	net.Conn
	sent atomic.Int64
	stop context.CancelFunc
}

func (w *countedWire) Write(b []byte) (int, error) {
	if w.stop != nil && w.sent.Load()+int64(len(b)) > 400000 {
		w.stop()
		w.Conn.Close()
		return 0, net.ErrClosed
	}
	n, err := w.Conn.Write(b)
	w.sent.Add(int64(n))
	return n, err
}

func require(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func await(t *testing.T, fn func() bool) {
	t.Helper()
	for until := time.Now().Add(10 * time.Second); time.Now().Before(until); {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("task state timed out")
}

func queueAccount(t *testing.T) *inventory.Adapter {
	t.Helper()
	a, _ := queueLogin(t)
	return a
}

func queueLogin(t *testing.T) (*inventory.Adapter, func() error) {
	t.Helper()
	return queueLoginFor(t, "example")
}

func queueLoginFor(t *testing.T, account string) (*inventory.Adapter, func() error) {
	t.Helper()
	claims, _ := json.Marshal(map[string]any{"role": "admin", "id": account, "exp": time.Now().Add(time.Hour).Unix(), "nonce": time.Now().UnixNano()})
	session := "fixture." + base64.RawURLEncoding.EncodeToString(claims) + ".test"
	adapter := inventory.WithTransport("http://127.0.0.1/api/v1", mockMOS(session))
	require(t, adapter.UseSession(session))
	return adapter, func() error {
		adapter.Forget()
		return adapter.UseSession(session)
	}
}

func queueNode(t *testing.T, f vmguard.QueueFixture, left bool, wire net.Conn) *control.Service {
	t.Helper()
	g := f.Order.Offer.Grant
	dir, native, node := f.Left, f.Send, g.Source
	if !left {
		dir, native, node = f.Right, f.Receive, g.Destination
	}
	adapter := queueAccount(t)
	platform, err := control.NewStoppedPlatform(f.Reopen(t, left), native, f.Preflight, func(ctx context.Context, _ vmguard.StoppedOrder) error { return ctx.Err() })
	require(t, err)
	platform.Relay = false
	platform.Connect = func(context.Context, vmguard.StoppedOrder) (net.Conn, error) { return wire, nil }
	s := &control.Service{Config: dir, Write: adapter, Jobs: tasks.NewService(dir, nil), NodeID: func() string { return node }, StoppedVM: platform}
	s.Jobs.CanExecute = adapter.Available
	s.Jobs.Execute = s.Execute
	f.Enroll(left, func() { localProposal(t, s, f.Order) })
	return s
}

func TestStoppedPlatformRequiresLocalChecks(t *testing.T) {
	f := vmguard.NewQueueFixture(t, false)
	c := f.Reopen(t, true)
	calls := 0
	reject := func(context.Context, vmguard.StoppedOrder) error {
		calls++
		return fmt.Errorf("private runtime diagnostic")
	}
	if _, err := control.NewStoppedPlatform(nil, f.Send, f.Preflight, reject); err == nil {
		t.Fatal("missing catalog")
	}
	if _, err := control.NewStoppedPlatform(c, nil, f.Preflight, reject); err == nil {
		t.Fatal("missing native interlock")
	}
	if _, err := control.NewStoppedPlatform(c, f.Send, nil, reject); err == nil {
		t.Fatal("missing preflight")
	}
	if _, err := control.NewStoppedPlatform(c, f.Send, f.Preflight, nil); err == nil {
		t.Fatal("missing compatibility check")
	}
	p, err := control.NewStoppedPlatform(c, f.Send, f.Preflight, reject)
	require(t, err)
	if !p.Relay || p.Connect != nil || p.Current(t.Context(), f.Order) != tasks.ErrVMTask || calls != 1 {
		t.Fatal("runtime refusal lost")
	}
	f.WithholdOrder(t)
	if p.Current(t.Context(), f.Order) != tasks.ErrVMTask || calls != 1 {
		t.Fatal("runtime called without local order")
	}
}

// Local enrollment, native exclusion, compatibility, the MOS server and
// byte relay are simulated. Each worker rebuilds a local catalog and
// reads the protected order. The coordinator signs real peer requests.
func TestStoppedVMTaskAcrossWorkerRestart(t *testing.T) {
	for _, third := range []bool{false, true} {
		t.Run(fmt.Sprint("third=", third), func(t *testing.T) {
			f := vmguard.NewQueueFixture(t, third)
			var accepted control.StoppedTasks
			for attempt := range 2 {
				ctx, stop := context.WithCancel(t.Context())
				t.Cleanup(stop)
				a, b := net.Pipe()
				t.Cleanup(func() { a.Close(); b.Close() })
				wire := &countedWire{Conn: a}
				if attempt == 0 {
					wire.stop = stop
				}
				left := queueNode(t, f, true, wire)
				right := queueNode(t, f, false, b)
				var group sync.WaitGroup
				events := make(chan string, 2)
				for _, s := range []*control.Service{left, right} {
					s.Jobs.Notify = func(_ context.Context, id, op, state string) { events <- id + " " + state }
					group.Add(1)
					go func() { defer group.Done(); s.Jobs.Run(ctx) }()
				}
				done := make(chan struct{})
				go func() { group.Wait(); close(done) }()
				t.Cleanup(func() { stop(); a.Close(); b.Close(); <-done })
				if attempt == 0 {
					await(t, func() bool { _, l := left.Jobs.Busy(); _, r := right.Jobs.Busy(); return l == nil && r == nil })
					coordinator := signedDashboard(t, f, left, right, nil)
					review, err := coordinator.ReviewStoppedPlan(t.Context(), control.StoppedPlanFor(f.Order))
					require(t, err)
					accepted, err = coordinator.ConfirmStoppedPlan(t.Context(), review)
					require(t, err)
					if _, err = coordinator.ConfirmStoppedPlan(t.Context(), review); err == nil {
						t.Fatal("order replay accepted")
					}
					select {
					case <-done:
					case <-time.After(12 * time.Second):
						t.Fatal("worker interruption did not occur")
					}
					if len(events) > 0 {
						t.Fatal("interruption recorded as completion")
					}
					f.Verify(t, false)
				} else {
					seen := map[string]bool{}
					for range 2 {
						select {
						case event := <-events:
							seen[event] = true
						case <-time.After(12 * time.Second):
							t.Fatal("recovered tasks did not finish")
						}
					}
					if !seen[accepted.Source+" succeeded"] || !seen[accepted.Destination+" succeeded"] {
						t.Fatal("original task identities did not finish", seen)
					}
					if wire.sent.Load() >= f.Order.Offer.Manifest.Length-100000 {
						t.Fatal("worker copied disk again")
					}
					stop()
					<-done
					f.Verify(t, true)
				}
			}
		})
	}
}
