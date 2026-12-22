package control

import (
	"bytes"
	"context"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testVMPort(t *testing.T) *vmPort {
	t.Helper()
	out, w := net.Pipe()
	t.Cleanup(func() { out.Close(); w.Close() })
	return &vmPort{version: vmStoppedRelay, enabled: func() bool { return true }, ctx: t.Context(), peer: "other", review: "current", reference: "order", until: time.Now().Add(time.Minute), out: out}
}

func TestVMRelaySingleUseAndFreshTicket(t *testing.T) {
	var b vmRelay
	p := testVMPort(t)
	if !b.open(p) || b.open(testVMPort(t)) {
		t.Fatal("registration was not exclusive")
	}
	if b.take(p.peer, p.review, p.ticket) != nil {
		t.Fatal("download before the peer found the worker")
	}
	if _, err := b.ready(t.Context(), p.peer, p.review, "different", vmStoppedRelay); err == nil {
		t.Fatal("another order matched the worker")
	}
	select {
	case <-p.matched:
		t.Fatal("unrelated lookup released the download")
	default:
	}
	ticket, err := b.ready(t.Context(), p.peer, p.review, p.reference, vmStoppedRelay)
	if err != nil || !id(ticket) {
		t.Fatal("no ticket")
	}
	if _, err := b.ready(t.Context(), p.peer, p.review, "other", vmStoppedRelay); err == nil ||
		b.take("other actor", p.review, ticket) != nil || b.take(p.peer, "other review", ticket) != nil ||
		b.take(p.peer, p.review, "stale") != nil {
		t.Fatal("did not bind actor, order, grant and ticket")
	}
	var wg sync.WaitGroup
	var winners atomic.Int32
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if b.take(p.peer, p.review, ticket) == p {
				winners.Add(1)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatal("ticket reused", winners.Load())
	}
	if _, err := b.ready(t.Context(), p.peer, p.review, p.reference, vmStoppedRelay); err == nil {
		t.Fatal("issued a consumed ticket")
	}
	b.forget(p)
	replacement := testVMPort(t)
	if !b.open(replacement) || b.take(p.peer, p.review, ticket) != nil {
		t.Fatal("old GET consumed a later attempt")
	}
	b.forget(p)
	if _, err := b.ready(t.Context(), replacement.peer, replacement.review, replacement.reference, vmStoppedRelay); err != nil {
		t.Fatal("new stream unavailable")
	}
	if b.take(p.peer, p.review, replacement.ticket) != replacement {
		t.Fatal("old cleanup detached new stream")
	}
	b.forget(replacement)
	for _, why := range []string{"expired", "cancelled", "withdrawn"} {
		next := testVMPort(t)
		ctx, cancel := context.WithCancel(t.Context())
		next.ctx = ctx
		if !b.open(next) {
			t.Fatal("no slot")
		}
		if _, err := b.ready(t.Context(), next.peer, next.review, next.reference, vmStoppedRelay); err != nil {
			t.Fatal(err)
		}
		switch why {
		case "expired":
			next.until = time.Now().Add(-time.Minute)
		case "cancelled":
			cancel()
		case "withdrawn":
			b.forget(next)
		}
		if b.take(next.peer, next.review, next.ticket) != nil {
			t.Fatal("accepted", why)
		}
		cancel()
		b.forget(next)
	}
}

func TestVMRelayWaitBoundAndCancellation(t *testing.T) {
	var b vmRelay
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	woke := make(chan bool, 4)
	for _, actor := range []string{"other", "b", "c", "d"} {
		go func() { _, err := b.ready(ctx, actor, "current", "order", vmStoppedRelay); woke <- err == nil }()
	}
	for {
		b.mu.Lock()
		n := len(b.waiting)
		b.mu.Unlock()
		if n == 4 {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("workers did not register")
		}
		time.Sleep(time.Millisecond)
	}
	for _, actor := range []string{"other", "e"} {
		if _, err := b.ready(ctx, actor, "current", "order", vmStoppedRelay); err == nil || ctx.Err() != nil {
			t.Fatal("waiter limit", actor)
		}
	}
	p := testVMPort(t)
	if !b.open(p) {
		t.Fatal("local worker blocked by waiting requests")
	}
	count := 0
	for range 4 {
		if <-woke {
			count++
		}
	}
	if count != 1 {
		t.Fatal("incorrect peers woke", count)
	}
	b.forget(p)
	cancel()
	if _, err := b.ready(ctx, p.peer, p.review, p.reference, vmStoppedRelay); err == nil || len(b.waiting) != 0 {
		t.Fatal("held cancelled waiter")
	}
}

type relayRecorder struct{ *httptest.ResponseRecorder }

func (relayRecorder) SetWriteDeadline(time.Time) error { return nil }

func TestVMRelayDirectionalLimits(t *testing.T) {
	for _, n := range []int64{-1, 0, math.MaxInt64} {
		if a, b := vmBudgets(n, true); a != 0 || b != 0 {
			t.Fatal("invalid length admitted")
		}
	}
	const length = 1 << 30
	a, b := vmBudgets(length, true)
	c, d := vmBudgets(length, false)
	if a != d || b != c || a != length+length/20+1<<20 || b != 1<<20 {
		t.Fatal("unbounded stream", a, b, c, d)
	}
	ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	out, writer := net.Pipe()
	defer writer.Close()
	defer out.Close()
	if writer.SetDeadline(time.Now().Add(time.Second)) != nil {
		t.Fatal("deadline")
	}
	port := &vmPort{ctx: ctx, out: out, limit: 37}
	done := make(chan int, 1)
	go func() { n, _ := writer.Write(bytes.Repeat([]byte{7}, 100)); done <- n }()
	w := relayRecorder{httptest.NewRecorder()}
	port.serve(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))
	if <-done != 37 || w.Body.Len() != 37 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("stream exceeded budget")
	}
}

func TestVMRelayCloseInterruptsBothDirections(t *testing.T) {
	in, feed := net.Pipe()
	out, writer := net.Pipe()
	defer feed.Close()
	defer out.Close()
	var calls atomic.Int32
	wire := &vmDuplex{Conn: in, write: writer, release: func() { calls.Add(1) }}
	if wire.SetDeadline(time.Now().Add(time.Second)) != nil {
		t.Fatal("deadline")
	}
	wait := make(chan error, 2)
	go func() { _, err := io.ReadFull(wire, make([]byte, 1)); wait <- err }()
	go func() { _, err := wire.Write([]byte{1}); wait <- err }()
	_ = wire.Close()
	_ = wire.Close()
	for range 2 {
		select {
		case err := <-wait:
			if err == nil {
				t.Fatal("unblocked without cancellation")
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("did not close both halves")
		}
	}
	if calls.Load() != 1 {
		t.Fatal("duplicate cleanup")
	}
}

func TestVMRelaySeparatesLiveAndStoppedWorkers(t *testing.T) {
	for _, version := range []int{vmLiveRelay, vmStoppedRelay} {
		other := vmLiveRelay
		if version == vmLiveRelay {
			other = vmStoppedRelay
		}
		var b vmRelay
		p := testVMPort(t)
		enabled := false
		p.version = version
		p.enabled = func() bool { return enabled }
		if b.open(p) {
			t.Fatal("opened a disabled port")
		}
		enabled = true
		if !b.open(p) {
			t.Fatal("missing relay")
		}
		for _, v := range []int{0, other, 3} {
			if _, err := b.ready(t.Context(), p.peer, p.review, p.reference, v); err == nil {
				t.Fatal("matched wrong mode")
			}
			if b.take(p.peer, p.review, p.ticket) != nil {
				t.Fatal("mismatched lookup released ticket")
			}
		}
		ticket, err := b.ready(t.Context(), p.peer, p.review, p.reference, version)
		must(t, err)
		enabled = false
		if b.take(p.peer, p.review, ticket) != nil {
			t.Fatal("consumed ticket after provider disabled")
		}
		b.forget(p)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		if _, err := b.ready(ctx, p.peer, p.review, p.reference, other); err == nil || ctx.Err() != nil {
			t.Fatal("late incompatible lookup waited for another worker")
		}
		cancel()
		// The previous refusal must never suppress a new local worker.
		next := testVMPort(t)
		next.version = other
		if !b.open(next) {
			t.Fatal("new local worker blocked")
		}
		fresh, err := b.ready(t.Context(), next.peer, next.review, next.reference, other)
		if err != nil || fresh == ticket || b.take(next.peer, next.review, fresh) != next {
			t.Fatal("failed to join the replacement worker")
		}
		b.forget(next)
	}
}
