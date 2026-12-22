package vmguard

import (
	"context"
	"io"
	"os"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

func simulatedBacking(p mos.Protection) func(context.Context, string, string, *os.File) mos.Protection {
	return func(context.Context, string, string, *os.File) mos.Protection { return p }
}
func (f *fixture) encrypted() {
	f.a.Encrypted = true
	f.s.protection = simulatedBacking(mos.ActiveLUKS2)
}

func TestProtectedVMBindsCurrentPool(t *testing.T) {
	f := newFixture(t)
	direct := f.read(t)
	f.encrypted()
	protected := f.read(t)
	if direct.Check(protected) == nil {
		t.Fatal("registration failed to bind protection")
	}
	for _, tc := range []struct {
		name      string
		encrypted bool
		actual    mos.Protection
	}{
		{"missing", true, mos.UnknownProtection},
		{"downgraded", true, mos.DirectDevice},
		{"unreviewed", false, mos.ActiveLUKS2},
		{"unknown-direct", false, mos.UnknownProtection},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, sys := f.a, f.s
			a.Encrypted = tc.encrypted
			sys.protection = simulatedBacking(tc.actual)
			if _, err := f.d.inspect(a, sys); err == nil {
				t.Fatal("accepted unapproved storage")
			}
			if _, err := sys.observe(f.d, a, true, nil); err == nil {
				t.Fatal("accepted destination directory")
			}
		})
	}
	seen := 0
	f.s.protection = func(_ context.Context, table, pool string, held *os.File) mos.Protection {
		here, e := held.Stat()
		want, err := os.Stat(f.a.Pool)
		if e != nil || err != nil || !os.SameFile(here, want) || table != f.s.mountinfo || pool != f.a.Pool {
			t.Fatal("wrong pool descriptor")
		}
		seen++
		if seen > 1 {
			return mos.UnknownProtection
		}
		return mos.ActiveLUKS2
	}
	if _, err := f.d.inspect(f.a, f.s); err == nil || seen != 2 {
		t.Fatal("changed device during approval")
	}
}

func TestProtectedVMStoppedRoundTrip(t *testing.T) {
	checkStoppedRoundTrip(t, storageRoute(t, true, true, true))
}

func TestProtectedVMRejectsWeakerDestination(t *testing.T) {
	x := storageRoute(t, true, true, false)
	if !x.offer.Grant.ProtectedVM {
		t.Fatal("missing requirement")
	}
	if _, err := x.receive(t.Context(), forbiddenFetch(t)); err == nil {
		t.Fatal("unprotected fetch")
	}
	if _, err := x.target.Placement(x.offer); err == nil {
		t.Fatal("unprotected placement")
	}
	if _, err := os.Lstat(x.path()); !os.IsNotExist(err) {
		t.Fatal("created staging file")
	}
	stripped := x.intent
	stripped.ProtectedVM = false
	tampered := x.offer
	tampered.Grant.ProtectedVM = false
	if x.slot.validOffer(x.receiver.Node, x.owner.Node, stripped, tampered) {
		t.Fatal("stripped protection from commitment")
	}
	direct, err := x.dst.d.offer(x.dst.a, stripped, x.offer.Manifest)
	must(t, err)
	source := x.stopped()
	source.intent = stripped
	if _, err := source.Placement(direct); err == nil {
		t.Fatal("source authorized stripped intent")
	}
	if _, err := source.Export(t.Context(), x.receiver.Node, x.sending, func(DiskOffer, *io.SectionReader) error { t.Fatal("disclosed disk"); return nil }); err == nil {
		t.Fatal("accepted stripped export")
	}
	x.inactive(t)
}

func TestProtectedVMUpgrade(t *testing.T) {
	x := storageRoute(t, true, false, true)
	x.run(t, true)
	x.positions(t, "transferred", "owner")
	dst := x.dst.read(t)
	if dst == (Registration{}) {
		t.Fatal("missing destination")
	}
	x.dst.s.protection = simulatedBacking(mos.DirectDevice)
	if _, err := x.dst.d.inspect(x.dst.a, x.dst.s); err == nil {
		t.Fatal("upgrade disappeared")
	}
}

func TestProtectedVMRechecksStream(t *testing.T) {
	x := storageRoute(t, true, true, true)
	current := mos.ActiveLUKS2
	x.src.s.protection = func(context.Context, string, string, *os.File) mos.Protection { return current }
	if _, err := x.stream(t.Context(), func(DiskOffer, *io.SectionReader) error {
		current = mos.UnknownProtection
		return nil
	}); err == nil || current != mos.UnknownProtection {
		t.Fatal("ignored backing change during export")
	}
	if _, err := x.handover(t.Context(), x.offer); err == nil {
		t.Fatal("released owner")
	}
	x.slot.sys.protection = simulatedBacking(mos.DirectDevice)
	if _, err := x.receive(t.Context(), forbiddenFetch(t)); err == nil {
		t.Fatal("staged after downgrade")
	}
	x.inactive(t)
}

func TestProtectedVMCatalogRestart(t *testing.T) {
	x := storageRoute(t, true, true, true)
	p := x.orderFor(t, x.receiver.Node)
	a, b := p.localBooks(t)
	for _, book := range []localBook{a, b} {
		c := book.open(t)
		intent := x.intent
		if _, err := c.enrolled(intent); err != nil {
			t.Fatal(err)
		}
		intent.ProtectedVM = false
		if _, err := c.enrolled(intent); (err == nil) != book.loc.Receiving {
			t.Fatal("wrong source class")
		}
		raw, err := c.layout.encode()
		must(t, err)
		cat, err := decodeCatalog(raw, c.layout.Boot)
		must(t, err)
		if !cat.Encrypted || cat.Version != 2 {
			t.Fatal("lost pool policy")
		}
		if !book.loc.Receiving {
			set, err := cat.set(ProtectedRoot{})
			must(t, err)
			if !set.guests[x.src.a.Name].Approval.Encrypted {
				t.Fatal("hook lost approval")
			}
		}
		cat.Encrypted = false
		if cat.valid() {
			t.Fatal("stripped catalog policy")
		}
		cat.Version = 1
		direct := book.host.system
		direct.protection = simulatedBacking(mos.DirectDevice)
		if v, err := direct.openVault(cat, book.host.pools); err == nil {
			v.dir.Close()
			t.Fatal("vault reused")
		}
		book.host.system = direct
		if _, err := book.host.stoppedCatalog(book.ledger, 61002, []StoppedLocation{book.loc}); err == nil {
			t.Fatal("unknown backing reopened")
		}
	}
}

func TestProtectedVMRechecksInterruptedReceive(t *testing.T) {
	x := storageRoute(t, true, true, true)
	x.partial(t)
	ok := x.slot.sys.protection
	x.slot.sys.protection = simulatedBacking(mos.UnknownProtection)
	if _, err := x.receive(t.Context(), forbiddenFetch(t)); err == nil {
		t.Fatal("resumed after losing proof")
	}
	x.inactive(t)
	x.slot.sys.protection = ok
	staged, err := x.receive(t.Context(), x.source(t, 137, len(x.data)))
	must(t, err)
	x.slot.sys.protection = simulatedBacking(mos.DirectDevice)
	if _, err := x.slot.PrepareStopped(t.Context(), x.receiver, x.owner.Node, x.intent, staged, x.receiving); err == nil {
		t.Fatal("installed on unapproved backing")
	}
	if _, err := os.Lstat(x.dst.d.disk); !os.IsNotExist(err) {
		t.Fatal("installed disk")
	}
	require, _, _, err := x.receiver.Inspect(x.intent.Workload)
	if err != nil || require != "" {
		t.Fatal("received authority on changed backing")
	}
}
