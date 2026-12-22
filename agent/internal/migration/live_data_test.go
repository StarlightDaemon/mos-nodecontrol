package migration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmchannel"
	"golang.org/x/sys/unix"
)

type dataMove struct {
	*participants
	send, receive vmchannel.DataPaths
	native        [4]*net.UnixConn
	wires         [4]*captureLive
	opened        atomic.Int32
	isolated      func() error
}

// Separate local endpoints for each direction and purpose. No listener.
func nativeDataPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	must(t, err)
	wrap := func(fd int) *net.UnixConn {
		f := os.NewFile(uintptr(fd), "native data")
		c, err := net.FileConn(f)
		must(t, f.Close())
		must(t, err)
		t.Cleanup(func() { c.Close() })
		must(t, c.SetDeadline(time.Now().Add(8*time.Second)))
		return c.(*net.UnixConn)
	}
	return wrap(pair[0]), wrap(pair[1])
}

func prepareData(t *testing.T, who string) *dataMove {
	t.Helper()
	return prepareStorageData(t, who, false)
}

func prepareStorageData(t *testing.T, who string, protected bool) *dataMove {
	t.Helper()
	x := &dataMove{participants: liveParticipants(t, who), isolated: diskOK}
	x.plan.SourceEncrypted, x.plan.DestinationEncrypted = protected, protected
	for _, a := range []*LiveApproval{&x.left, &x.right} {
		a.Plan = x.plan
		a.Current = acceptLive(*a)
	}
	x.prepare(t)
	must(t, x.s.StartLiveCopy(x.plan.Destination, x.slot, diskOK, func(s LiveStream) error {
		x.stream = s
		return nil
	}))
	x.paths(t)
	return x
}

func (x *dataMove) paths(t *testing.T) {
	t.Helper()
	for i := range 2 {
		a, b := net.Pipe()
		x.wires[i], x.wires[i+2] = &captureLive{Conn: a}, &captureLive{Conn: b}
	}
	for i, path := range []*vmchannel.DataPath{&x.send.State, &x.send.Disk, &x.receive.State, &x.receive.Disk} {
		conn, other := nativeDataPair(t)
		x.native[i] = other
		*path = vmchannel.DataPath{Wire: x.wires[i], Limit: 4 << 20, Open: func(ctx context.Context) (*net.UnixConn, error) {
			x.opened.Add(1)
			return conn, ctx.Err()
		}}
	}
	t.Cleanup(x.send.Close)
	t.Cleanup(x.receive.Close)
}

func (x *dataMove) start(ctx context.Context) <-chan error {
	results := make(chan error, 2)
	go func() { results <- x.s.SendLiveData(ctx, x.left, x.stream, x.send) }()
	go func() { results <- x.d.ReceiveLiveData(ctx, x.right, x.slot, receiverProcess, x.isolated, x.receive) }()
	return results
}

func expectData(t *testing.T, results <-chan error, want error) {
	t.Helper()
	first, second := <-results, <-results
	if first != want || second != want {
		t.Fatal("unexpected data outcome", first, second)
	}
}

func TestLiveDataCopiedDispatchCannotRetry(t *testing.T) {
	p := runningPair(t)
	p.prepare(t)
	must(t, p.s.StartLiveCopy(p.plan.Destination, p.slot, diskOK, func(s LiveStream) error {
		p.stream = s
		return nil
	}))
	second := p.stream
	denied(t, p.d.AdmitIncoming(p.plan.Source, p.stream, receiverProcess, notReady))
	denied(t, p.d.AdmitIncoming(p.plan.Source, second, receiverProcess, diskOK))
	p.inspect(t, liveSending, liveIncoming)
	denied(t, p.s.StartLiveCopy(p.plan.Destination, p.slot, diskOK, func(LiveStream) error {
		t.Fatal("reconstructed lost dispatch")
		return nil
	}))
}

func TestLiveDataFullReplica(t *testing.T) {
	for _, who := range []string{"source", "destination", "third", "protected"} {
		t.Run(who, func(t *testing.T) {
			actor := who
			if who == "protected" {
				actor = "third"
			}
			x := prepareStorageData(t, actor, who == "protected")
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			results := x.start(ctx)
			messages := make([][]byte, 4)
			for i, label := range []string{"state pages", "disk writes", "state status", "disk answers"} {
				messages[i] = bytes.Repeat([]byte("private "+label+" "), 15000+i)
			}
			done := make(chan bool, 8)
			for i, socket := range x.native {
				go func() {
					n, err := socket.Write(messages[i])
					done <- err == nil && n == len(messages[i]) && socket.CloseWrite() == nil
				}()
				go func() {
					got, err := io.ReadAll(socket)
					done <- err == nil && bytes.Equal(got, messages[i^2])
				}()
			}
			expectData(t, results, nil)
			for range 8 {
				if !<-done {
					t.Fatal("incomplete or swapped native stream")
				}
			}
			if x.opened.Load() != 4 || ctx.Err() != nil {
				t.Fatal("incorrect native admission")
			}
			x.inspect(t, liveSending, liveReceiving)
			for _, wire := range x.wires {
				for _, private := range []string{"private state", "private disk", x.left.Request, x.plan.Transaction, x.slot.r.Slot, x.plan.Workload} {
					if bytes.Contains(wire.data.Bytes(), []byte(private)) {
						t.Fatal("transfer disclosed native data")
					}
				}
			}
			if body, err := json.Marshal(x.stream); err != nil || string(body) != "{}" || bytes.Contains([]byte(fmt.Sprintf("%v %#v", x.stream, x.send)), []byte(x.slot.r.Slot)) {
				t.Fatal("dispatch escaped diagnostics")
			}
			refuseVMStart(t, x.d)
			refuseVMStart(t, x.s)
			x.pauseTarget(t)
			paused := deliver[LivePause](t, x.participants, true)
			_, err := x.s.RelinquishLive(x.plan.Destination, paused, checkpoint, diskOK)
			denied(t, err)
			must(t, x.watching.RecordExit(diskOK))
			_, err = x.s.RelinquishLive(x.plan.Destination, paused, checkpoint, diskOK)
			must(t, err)
			grant := deliver[LiveGrant](t, x.participants, true)
			must(t, x.d.AcceptLive(x.plan.Source, grant, receiverProcess, diskOK))
			must(t, x.d.ResumeLive(grant, receiverProcess, diskOK, diskOK))
			_, err = x.d.VerifyLiveRunning(grant, receiverProcess, diskOK)
			must(t, err)
			must(t, x.s.ConfirmLive(x.plan.Destination, deliver[LiveRunning](t, x.participants, true)))
		})
	}
}

func TestLiveDataDriftBeforeTLS(t *testing.T) {
	x := prepareData(t, "third")
	must(t, federation.SetAccess(x.right.StateDir, x.right.Controller))
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	expectData(t, x.start(ctx), ErrAuthority)
	if ctx.Err() != nil || x.opened.Load() != 0 {
		t.Fatal("accepted obsolete controller or stalled")
	}
	x.inspect(t, liveSending, liveIncoming)
}

func TestLiveDataRefusesBeforeOpen(t *testing.T) {
	for _, what := range []string{"swapped", "no disk", "no state", "wrong budget", "disk too small", "unbounded", "native refusal", "wrong session", "wrong slot", "wrong binding", "cancelled", "source exited", "request changed", "no dispatch"} {
		t.Run(what, func(t *testing.T) {
			x := prepareData(t, "third")
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			want := liveIncoming
			switch what {
			case "swapped":
				x.receive.State.Wire, x.receive.Disk.Wire = x.receive.Disk.Wire, x.receive.State.Wire
			case "no disk":
				x.receive.Disk.Open = nil
			case "no state":
				x.send.State.Wire.Close()
				x.send.State.Wire = nil
			case "wrong budget":
				x.receive.Disk.Limit++
			case "disk too small":
				x.send.Disk.Limit = x.plan.Bytes - 1
			case "unbounded":
				ctx = t.Context()
			case "native refusal":
				x.isolated = notReady
			case "wrong session":
				x.stream.r.Session = x.left.Request
			case "wrong slot":
				x.slot.r.Slot = x.right.Request
			case "wrong binding":
				x.s.binding = x.d.binding
			case "cancelled":
				_, err := x.d.CancelIncoming(x.slot, diskOK)
				must(t, err)
				want = liveCancelled
			case "source exited":
				must(t, x.watching.RecordExit(diskOK))
			case "request changed":
				x.right.Request = x.plan.Workload
				x.right.Current = acceptLive(x.right)
			case "no dispatch":
				x.stream = LiveStream{r: x.slot.r}
			}
			expectData(t, x.start(ctx), ErrAuthority)
			if ctx.Err() != nil || x.opened.Load() != 0 {
				t.Fatal("opened a native connection or stalled")
			}
			x.inspect(t, liveSending, want)
			refuseVMStart(t, x.s)
			refuseVMStart(t, x.d)
		})
	}
}

func TestLiveDataConsumesFailedAttempt(t *testing.T) {
	x := prepareData(t, "source")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	copyOfToken := x.stream
	x.receive.Disk.Limit++
	expectData(t, x.start(ctx), ErrAuthority)
	x.stream = copyOfToken
	x.paths(t)
	expectData(t, x.start(ctx), ErrAuthority)
	if x.opened.Load() != 0 || ctx.Err() != nil {
		t.Fatal("reused dispatch")
	}
	x.inspect(t, liveSending, liveIncoming)
	ack, err := x.d.CancelIncoming(x.slot, diskOK)
	must(t, err)
	must(t, x.s.CancelSending(x.plan.Destination, ack, diskOK))
	refuseVMStart(t, x.s)
	refuseVMStart(t, x.d)
}

func TestLiveDataOnlyOneConcurrentConsumer(t *testing.T) {
	x := prepareData(t, "source")
	var taken atomic.Int32
	start := make(chan struct{})
	done := make(chan struct{}, 24)
	for range 24 {
		s := x.stream
		go func() {
			<-start
			if s.take() {
				taken.Add(1)
			}
			done <- struct{}{}
		}()
	}
	close(start)
	for range 24 {
		<-done
	}
	if taken.Load() != 1 {
		t.Fatal("dispatch shared by concurrent workers")
	}
	denied(t, x.d.AdmitIncoming(x.plan.Source, x.stream, receiverProcess, diskOK))
	x.inspect(t, liveSending, liveIncoming)
}

func (x *dataMove) started(t *testing.T, ctx context.Context) <-chan error {
	t.Helper()
	results := x.start(ctx)
	for i := range 2 {
		var first [1]byte
		_, err := x.native[i].Write([]byte{byte(i + 1)})
		must(t, err)
		_, err = io.ReadFull(x.native[i+2], first[:])
		must(t, err)
		if first[0] != byte(i+1) {
			t.Fatal("swapped path")
		}
	}
	return results
}

func TestLiveDataRevocationAndLoss(t *testing.T) {
	for _, what := range []string{"active", "idle", "exit", "disconnect", "cancel", "budget"} {
		t.Run(what, func(t *testing.T) {
			x := prepareData(t, "third")
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			if what == "budget" {
				x.send.Disk.Limit = x.plan.Bytes
				x.receive.Disk.Limit = x.plan.Bytes
			}
			results := x.started(t, ctx)
			if what == "budget" {
				remaining := bytes.Repeat([]byte{4}, int(x.plan.Bytes)-1)
				_, err := x.native[1].Write(remaining)
				must(t, err)
				_, err = io.ReadFull(x.native[3], remaining)
				must(t, err)
			}
			switch what {
			case "active", "idle":
				must(t, federation.SetAccess(x.left.StateDir, x.left.Controller))
			case "exit":
				must(t, x.watching.RecordExit(diskOK))
			case "disconnect":
				must(t, x.receive.State.Wire.Close())
			case "cancel":
				cancel()
			}
			if what == "active" || what == "exit" || what == "budget" {
				_, _ = x.native[1].Write([]byte{3})
			}
			expectData(t, results, ErrAuthority)
			if ctx.Err() == context.DeadlineExceeded {
				t.Fatal("failed to interrupt the other stream")
			}
			if rest, _ := io.ReadAll(x.native[3]); len(rest) != 0 {
				t.Fatal("disk data delivered after loss")
			}
			x.inspect(t, liveSending, liveReceiving)
			_, err := x.d.CancelIncoming(x.slot, diskOK)
			denied(t, err)
			_, err = x.d.CancelReceiver(x.slot, sourceProcess, diskOK, diskOK)
			denied(t, err)
			_, err = x.d.CancelReceiver(x.slot, receiverProcess, notReady, diskOK)
			denied(t, err)
			refuseVMStart(t, x.s)
			refuseVMStart(t, x.d)
		})
	}
}

func TestLiveDataDiskCanPrecedeState(t *testing.T) {
	x := prepareData(t, "source")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	release := make(chan struct{})
	for _, p := range []*vmchannel.DataPath{&x.send.State, &x.receive.State} {
		open := p.Open
		p.Open = func(ctx context.Context) (*net.UnixConn, error) {
			select {
			case <-release:
				return open(ctx)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	results := x.start(ctx)
	for _, i := range []int{1, 0} {
		if i == 0 {
			close(release)
		}
		payload := []byte{byte(i + 1), 0, 1, 2}
		_, err := x.native[i].Write(payload)
		must(t, err)
		must(t, x.native[i].CloseWrite())
		got, err := io.ReadAll(x.native[i+2])
		must(t, err)
		if !bytes.Equal(got, payload) {
			t.Fatal("lost native data")
		}
		must(t, x.native[i+2].CloseWrite())
		if extra, err := io.ReadAll(x.native[i]); err != nil || len(extra) != 0 {
			t.Fatal("unexpected reply")
		}
	}
	expectData(t, results, nil)
	x.inspect(t, liveSending, liveReceiving)
}

func TestLiveDataStalledPeer(t *testing.T) {
	x := prepareData(t, "destination")
	ctx, cancel := context.WithTimeout(t.Context(), 125*time.Millisecond)
	defer cancel()
	// No destination worker reads either connection.
	denied(t, x.s.SendLiveData(ctx, x.left, x.stream, x.send))
	if x.opened.Load() != 0 {
		t.Fatal("opened a native socket without a peer")
	}
	for _, c := range x.wires[2:] {
		if c.SetDeadline(time.Now()) == nil {
			t.Fatal("left a connection open")
		}
	}
	x.inspect(t, liveSending, liveIncoming)
}

func TestLiveDataDiscardBeforeAuthentication(t *testing.T) {
	x := prepareData(t, "source")
	first := x.stream
	x.stream.Discard()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	x.stream = first
	expectData(t, x.start(ctx), ErrAuthority)
	if x.opened.Load() != 0 || ctx.Err() != nil {
		t.Fatal("reused locally refused dispatch")
	}
	x.inspect(t, liveSending, liveIncoming)
}

func TestLiveSocketChecksUseBothLocalDecisions(t *testing.T) {
	x := prepareData(t, "third")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	must(t, x.s.CheckSendSockets(ctx, x.left, x.stream))
	must(t, x.d.CheckReceiveSockets(ctx, x.right, x.slot))
	denied(t, x.d.CheckSendSockets(ctx, x.left, x.stream))
	denied(t, x.s.CheckReceiveSockets(ctx, x.right, x.slot))
	denied(t, x.s.CheckSendSockets(t.Context(), x.left, x.stream))
	bad := x.slot
	bad.r.Slot = x.left.Request
	denied(t, x.d.CheckReceiveSockets(ctx, x.right, bad))
	altered := x.left
	altered.Current = nil
	denied(t, x.s.CheckSendSockets(ctx, altered, x.stream))
	must(t, x.d.AdmitIncoming(x.plan.Source, x.stream, receiverProcess, diskOK))
	denied(t, x.s.CheckSendSockets(ctx, x.left, x.stream))
	denied(t, x.d.CheckReceiveSockets(ctx, x.right, x.slot))
	x.inspect(t, liveSending, liveReceiving)
}
