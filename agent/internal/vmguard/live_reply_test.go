package vmguard

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

func deliverLiveReply[T migration.LiveReply](t *testing.T, ctx context.Context, sender, receiver LiveOperation, want T) T {
	t.Helper()
	left, right := net.Pipe()
	out, in := &captureConn{Conn: left}, &captureConn{Conn: right}
	result := make(chan error, 1)
	var leftRef, rightRef string
	go func() {
		sent, err := ExchangeLiveReply[T](ctx, sender, func(_ context.Context, ref string) (net.Conn, error) {
			leftRef = ref
			return out, nil
		})
		var empty T
		if sent != empty {
			err = ErrTransfer
		}
		result <- err
	}()
	got, err := ExchangeLiveReply[T](ctx, receiver, func(_ context.Context, ref string) (net.Conn, error) {
		rightRef = ref
		return in, nil
	})
	sent := <-result
	must(t, err)
	must(t, sent)
	if got != want {
		t.Fatal("wrong durable reply")
	}
	if leftRef != rightRef || len(leftRef) != 64 {
		t.Fatal("different relay references")
	}
	plan := sender.channel.Plan
	for _, c := range []*captureConn{out, in} {
		for _, secret := range [][]byte{[]byte(plan.Workload), []byte(sender.channel.Request), []byte(sender.channel.StateDir), plan.Review[:]} {
			if bytes.Contains(c.Bytes(), secret) {
				t.Fatal("private approval on relay")
			}
		}
	}
	return got
}

func TestLiveReplyClosedStreamOnRefusal(t *testing.T) {
	for _, sender := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		left, right := net.Pipe()
		var err error
		if sender {
			err = SendLiveReply[migration.LiveOffer](ctx, left, LiveOperation{})
		} else {
			_, err = ReceiveLiveReply[migration.LiveSlot](ctx, left, LiveOperation{})
		}
		cancel()
		_ = right.SetReadDeadline(time.Now().Add(time.Second))
		n, readErr := right.Read(make([]byte, 1))
		right.Close()
		if err != ErrTransfer || n != 0 || readErr == nil {
			t.Fatal("usable reply stream")
		}
		if e, ok := readErr.(net.Error); ok && e.Timeout() {
			t.Fatal("unclosed reply stream")
		}
	}
}

func TestLiveReplySilentPeerDoesNotBlockExit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	c := liveConsents(t, ctx, "dashboard")
	_, id := confirmLive(t, ctx, c.a, c.leftTask)
	src, err := c.a.ResumeLive(ctx, c.leftTask, id)
	must(t, err)
	offer, err := src.Offer(ctx)
	must(t, err)
	l, r := net.Pipe()
	defer r.Close()
	done := make(chan error, 1)
	go func() { done <- SendLiveReply[migration.LiveOffer](ctx, l, src) }()
	// Leave the TLS handshake blocked on the remainder of its first write.
	must(t, r.SetReadDeadline(time.Now().Add(5*time.Second)))
	var b [1]byte
	n, err := r.Read(b[:])
	must(t, err)
	if n != 1 {
		t.Fatal("no handshake")
	}
	before, err := c.x.b.guard.RecoverLive(src.channel.Plan)
	must(t, err)
	if before.Offer != offer || before.DispatchRecorded || before.SourceExited {
		t.Fatal("unexpected offer")
	}
	c.x.exit(t)
	mid, err := c.x.b.guard.RecoverLive(src.channel.Plan)
	must(t, err)
	if mid.Offer != offer || !mid.SourceExited || mid.DispatchRecorded || ctx.Err() != nil {
		t.Fatal("could not record independent exit")
	}
	select {
	case <-done:
		t.Fatal("connection already ended")
	default:
	}
	cancel()
	select {
	case err := <-done:
		if err != ErrTransfer {
			t.Fatal("unexpected handshake result")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled handshake still blocked")
	}
	after, err := c.x.b.guard.RecoverLive(src.channel.Plan)
	must(t, err)
	if after != mid {
		t.Fatal("cancelled transport changed state")
	}
	if _, err = c.x.b.guard.ReserveStart(); err == nil {
		t.Fatal("connection loss allowed a second launch")
	}
}
