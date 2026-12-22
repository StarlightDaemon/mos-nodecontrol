package vmguard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func exactProposal(want StoppedProposal) func(context.Context, StoppedProposal) error {
	return func(ctx context.Context, got StoppedProposal) error {
		if got != want {
			return ErrTransfer
		}
		return ctx.Err()
	}
}

func (p permittedMove) propose(t *testing.T, left, right localBook, q StoppedProposal) (StoppedAgreement, StoppedAgreement) {
	t.Helper()
	a, err := left.open(t).PlanStopped(t.Context(), p.source.StateDir, q, p.sending, exactProposal(q))
	must(t, err)
	b, err := right.open(t).PlanStopped(t.Context(), p.targetRequest.StateDir, q, p.receiving, exactProposal(q))
	must(t, err)
	return a, b
}

type agreementResult struct {
	reference string
	err       error
}

func exchangeProposals(t *testing.T, a, b StoppedAgreement, success bool) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	x, y := net.Pipe()
	left, right := &captureConn{Conn: x}, &captureConn{Conn: y}
	done := make(chan agreementResult, 1)
	go func() {
		ref, err := a.Agree(ctx, left)
		done <- agreementResult{ref, err}
	}()
	ref, err := b.Agree(ctx, right)
	result := <-done
	if ctx.Err() != nil {
		t.Fatal("agreement did not finish within the deadline")
	}
	for _, side := range []agreementResult{result, {ref, err}} {
		if success {
			if side.err != nil || len(side.reference) != 64 || side.reference != ref {
				t.Fatalf("missing or inconsistent order: sender %v receiver %v", result.err, err)
			}
		} else if side.reference != "" || side.err != ErrTransfer {
			t.Fatal("no agreement expected")
		}
	}
	for _, wire := range []*captureConn{left, right} {
		if wire.Len() > 16<<10 {
			t.Fatal("unexpected proposal size")
		}
		for _, secret := range []string{"private-disk-marker", a.proposal.Request, a.proposal.Intent.Workload, a.binding.StateDir, a.binding.Access.Review} {
			if secret != "" && bytes.Contains(wire.Bytes(), []byte(secret)) {
				t.Fatal("unprotected proposal data")
			}
		}
	}
	return ref
}

// Exercise the same two independent proposal endpoints in the signed task
// integration tests. Neither host receives the other's catalog or order.
func (p permittedMove) agreeOrder(t *testing.T, left, right localBook, actor string) StoppedOrder {
	t.Helper()
	q := StoppedProposal{uuid.NewString(), actor, p.intent}
	a, b := p.propose(t, left, right, q)
	ref := exchangeProposals(t, a, b, true)
	one, err := left.open(t).Resolve(t.Context(), q.Request)
	must(t, err)
	two, err := right.open(t).Resolve(t.Context(), q.Request)
	must(t, err)
	if one != two || one.Initiator != actor || one.Offer != p.offer || ref != one.Reference() {
		t.Fatal("inconsistent independently recorded orders")
	}
	return one
}

func TestStoppedAgreementAcrossMembers(t *testing.T) {
	for _, actor := range []string{"source", "destination", "dashboard"} {
		t.Run(actor, func(t *testing.T) {
			p := permissionCase(t, actor)
			left, right := p.localBooks(t)
			expect := p.source.Order
			q := StoppedProposal{expect.Request, expect.Initiator, p.intent}
			a, b := p.propose(t, left, right, q)
			duplicate := a
			if exchangeProposals(t, a, b, true) != expect.Reference() {
				t.Fatal("wrong proposal")
			}
			p.positions(t, "fenced", "")
			for _, book := range []localBook{left, right} {
				must(t, book.open(t).Current(t.Context(), expect))
				entries, err := os.ReadDir(book.ledger.Dir)
				must(t, err)
				for _, e := range entries {
					if filepath.Ext(e.Name()) == ".decision" {
						t.Fatal("proposal granted permission")
					}
				}
			}
			if _, err := os.Lstat(p.dst.d.disk); !os.IsNotExist(err) {
				t.Fatal("installed disk")
			}
			for _, v := range []any{q, a, b} {
				raw, err := json.Marshal(v)
				if err != nil || string(raw) != "{}" || len(fmt.Sprintf("%#v", v)) > 80 {
					t.Fatal("public enrollment fields")
				}
			}
			a2, b2 := p.propose(t, left, right, q)
			exchangeProposals(t, duplicate, b2, false)
			_, b2 = p.propose(t, left, right, q)
			if exchangeProposals(t, a2, b2, true) != expect.Reference() {
				t.Fatal("repeat changed proposal")
			}
			p.confirm(t)
			p.transfer(t, true, 0)
			p.positions(t, "transferred", "owner")
			if _, err := left.open(t).PlanStopped(t.Context(), p.source.StateDir, q, p.sending, exactProposal(q)); err != ErrTransfer {
				t.Fatal("new proposal after handover")
			}
		})
	}
}

type agreementChange struct {
	native NativeExclusion
	at     int
	change func()
}

func (x *agreementChange) WithStopped(ctx context.Context, a Approval, fn func() error) error {
	x.at--
	if x.at == 0 {
		x.change()
	}
	return x.native.WithStopped(ctx, a, fn)
}

func TestStoppedAgreementRefusesDrift(t *testing.T) {
	for _, what := range []string{"request", "initiator", "transaction", "layout", "slot", "write", "stale vault", "grant", "controller", "no exclusion", "withdrawn", "one sided"} {
		t.Run(what, func(t *testing.T) {
			p := permissionCase(t, "dashboard")
			left, right := p.localBooks(t)
			o := p.source.Order
			q := StoppedProposal{o.Request, o.Initiator, p.intent}
			a, b := p.propose(t, left, right, q)
			switch what {
			case "request", "initiator", "transaction":
				other := q
				switch what {
				case "request":
					other.Request = uuid.NewString()
				case "initiator":
					other.Initiator = p.receiver.Node
				case "transaction":
					other.Intent.Transaction = uuid.NewString()
				}
				var err error
				b, err = right.open(t).PlanStopped(t.Context(), p.targetRequest.StateDir, other, p.receiving, exactProposal(other))
				must(t, err)
			case "layout":
				right.loc.Definition.portable[0] ^= 1
				_, b = p.propose(t, left, right, q)
			case "slot":
				b.native = &agreementChange{p.receiving, 1, func() { rawFile(t, p.dst.d.disk, p.dst.a) }}
			case "write":
				b.native = &agreementChange{p.receiving, 1, func() { update(t, p.src.d.disk, 1, "change after read") }}
			case "stale vault":
				must(t, os.Rename(right.ledger.Dir, right.ledger.Dir+".old"))
				must(t, os.Mkdir(right.ledger.Dir, 0700))
			case "grant":
				a.native = &controllerChange{at: 2, dir: p.source.StateDir, node: p.receiver.Node, base: p.sending}
			case "controller":
				b.native = &controllerChange{at: 1, dir: p.targetRequest.StateDir, node: o.Initiator, base: p.receiving}
			case "no exclusion":
				b.native = skip{}
			case "withdrawn":
				allow := true
				var err error
				b, err = right.open(t).PlanStopped(t.Context(), p.targetRequest.StateDir, q, p.receiving, func(context.Context, StoppedProposal) error {
					if !allow {
						return ErrTransfer
					}
					return nil
				})
				must(t, err)
				allow = false
			case "one sided":
				// The source persisted, but the receiver cannot take its
				// final native lock. Only a fresh, identical exchange can finish.
				b.native = &declineFinal{base: p.receiving}
			}
			exchangeProposals(t, a, b, false)
			p.positions(t, "fenced", "")
			if what == "one sided" {
				must(t, left.open(t).Current(t.Context(), o))
				if right.open(t).Current(t.Context(), o) == nil {
					t.Fatal("unexpected receiver publication")
				}
				if err := p.stopped().CheckStopped(t.Context(), p.source, [32]byte{1}); err == nil {
					t.Fatal("proposal replaced a decision")
				}
				a, b = p.propose(t, left, right, q)
				if exchangeProposals(t, a, b, true) != o.Reference() {
					t.Fatal("could not reconcile identical proposal")
				}
				p.positions(t, "fenced", "")
				return
			}
			for _, book := range []localBook{left, right} {
				if _, err := os.Lstat(filepath.Join(book.ledger.Dir, orderName(q.Request))); !os.IsNotExist(err) {
					t.Fatal("unagreed record")
				}
			}
		})
	}
}

type declineFinal struct {
	base NativeExclusion
	seen bool
}

func (x *declineFinal) WithStopped(ctx context.Context, a Approval, fn func() error) error {
	if x.seen {
		return ErrTransfer
	}
	x.seen = true
	return x.base.WithStopped(ctx, a, fn)
}

func TestStoppedAgreementRequiresLocalAuthority(t *testing.T) {
	p := permissionCase(t, "source")
	left, right := p.localBooks(t)
	q := StoppedProposal{uuid.NewString(), p.owner.Node, p.intent}
	c := left.open(t)
	for _, what := range []string{"invalid", "path", "unsigned", "unknown", "reversed", "digest", "live", "alias", "foreign", "different", "native", "cancel"} {
		input := q
		dir := p.source.StateDir
		ctx, cancel := context.WithCancel(t.Context())
		native, check := p.sending, exactProposal(q)
		switch what {
		case "invalid":
			input.Request = ""
		case "path":
			input.Request = "../vm"
		case "unsigned":
			check = nil
		case "unknown":
			input.Initiator = uuid.NewString()
		case "reversed":
			input.Intent.Source, input.Intent.Destination = input.Intent.Destination, input.Intent.Source
		case "digest":
			input.Intent.Digest = p.offer.Grant.Digest
		case "live":
			input.Intent.KeepStopped = false
		case "alias":
			input.Intent.Workload = uuid.NewString()
		case "foreign":
			dir = p.targetRequest.StateDir
		case "different":
			input.Request = uuid.NewString()
		case "native":
			native = nil
		case "cancel":
			cancel()
		}
		if what != "unsigned" && what != "different" {
			check = exactProposal(input)
		}
		_, err := c.PlanStopped(ctx, dir, input, native, check)
		cancel()
		if err != ErrTransfer {
			t.Fatal("unexpected admission", what)
		}
	}
	a, b := p.propose(t, left, right, q)
	a.binding.Current = func(context.Context) error { t.Fatal("unbounded callback"); return nil }
	x, y := net.Pipe()
	defer y.Close()
	if ref, err := a.Agree(context.Background(), x); ref != "" || err != ErrTransfer || y.SetReadDeadline(time.Now()) == nil {
		t.Fatal("unbounded connection")
	}
	exchangeProposals(t, a, b, false)
	p.positions(t, "fenced", "")
}

// Drop the final response after the receiving process has committed, at a
// point where neither process is allowed to infer an approved transfer.
type dropReceipt struct {
	base  NativeExclusion
	wire  net.Conn
	steps int
}

func (d *dropReceipt) WithStopped(ctx context.Context, a Approval, fn func() error) error {
	if err := d.base.WithStopped(ctx, a, fn); err != nil {
		return err
	}
	d.steps++
	if d.steps == 2 {
		_ = d.wire.Close()
	}
	return nil
}

func TestStoppedAgreementLossAfterPublication(t *testing.T) {
	p := permissionCase(t, "dashboard")
	left, right := p.localBooks(t)
	expect := p.source.Order
	q := StoppedProposal{expect.Request, expect.Initiator, p.intent}
	a, b := p.propose(t, left, right, q)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	x, y := net.Pipe()
	b.native = &dropReceipt{base: p.receiving, wire: y}
	done := make(chan agreementResult, 1)
	go func() {
		ref, err := a.Agree(ctx, x)
		done <- agreementResult{ref, err}
	}()
	ref, err := b.Agree(ctx, y)
	if result := <-done; result.reference != "" || result.err != ErrTransfer || ref != "" || err != ErrTransfer || ctx.Err() != nil {
		t.Fatal("lost receipt acknowledged")
	}
	for _, book := range []localBook{left, right} {
		must(t, book.open(t).Current(ctx, expect))
	}
	p.positions(t, "fenced", "")
	// The disk is measured again on a new request. A different digest
	// cannot replace the order that survived the broken connection.
	a, b = p.propose(t, left, right, q)
	if exchangeProposals(t, a, b, true) != expect.Reference() {
		t.Fatal("wrong recovered order")
	}
	update(t, p.src.d.disk, 11, "different bytes")
	a, b = p.propose(t, left, right, q)
	exchangeProposals(t, a, b, false)
	for _, book := range []localBook{left, right} {
		must(t, book.open(t).Current(ctx, expect))
	}
	p.positions(t, "fenced", "")
}

type recordInput struct {
	*bytes.Reader
	output bytes.Buffer
}

func (r *recordInput) Write(b []byte) (int, error) { return r.output.Write(b) }
func TestStoppedAgreementInvalidMeasurements(t *testing.T) {
	p := permissionCase(t, "destination")
	left, right := p.localBooks(t)
	o := p.source.Order
	q := StoppedProposal{o.Request, o.Initiator, p.intent}
	a, b := p.propose(t, left, right, q)
	data := bytes.Repeat([]byte{7}, 96)
	for _, body := range [][]byte{nil, make([]byte, 32), data[:31], data[:63], data[:64], data[:95], data} {
		for _, read := range []func(context.Context, io.ReadWriter, *StoppedOrder) error{a.proposeSource, b.proposeDestination} {
			conn := &recordInput{Reader: bytes.NewReader(body)}
			order := StoppedOrder{Request: q.Request, Initiator: q.Initiator}
			if read(t.Context(), conn, &order) != ErrTransfer {
				t.Fatal("malformed proposal accepted")
			}
		}
	}
	for _, book := range []localBook{left, right} {
		if _, err := book.open(t).Resolve(t.Context(), q.Request); err == nil {
			t.Fatal("unexpected durable publication")
		}
	}
	p.positions(t, "fenced", "")
}
