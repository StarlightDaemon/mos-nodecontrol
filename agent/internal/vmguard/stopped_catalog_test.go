package vmguard

import (
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

type localBook struct {
	host   launchHost
	ledger migration.Ledger
	loc    StoppedLocation
}

func (b localBook) open(t *testing.T) *StoppedCatalog {
	t.Helper()
	c, err := b.host.stoppedCatalog(b.ledger, 61002, []StoppedLocation{b.loc})
	must(t, err)
	return c
}

func (p permittedMove) localBooks(t *testing.T) (localBook, localBook) {
	t.Helper()
	host := func(f fixture) launchHost {
		return launchHost{boot: uuid.NewString(), pools: filepath.Dir(f.a.Pool), system: f.s}
	}
	a := localBook{host(p.src), p.owner, StoppedLocation{Workload: p.intent.Workload, Definition: p.src.d, Approval: p.src.a, Source: p.approved}}
	b := localBook{host(p.dst), p.receiver, StoppedLocation{Workload: p.intent.Workload, Definition: p.dst.d, Approval: p.dst.a, Receiving: true, Prior: p.target.Prior}}
	return a, b
}

func TestStoppedCatalogReopen(t *testing.T) {
	p := permissionCase(t, "dashboard")
	a, b := p.localBooks(t)
	o, ctx := p.source.Order, t.Context()
	for _, book := range []localBook{a, b} {
		c := book.open(t)
		if _, err := c.Resolve(ctx, o.Request); err == nil {
			t.Fatal("fabricated order")
		}
		must(t, c.Remember(ctx, o))
		must(t, c.Remember(ctx, o))
		c = book.open(t)
		got, err := c.Resolve(ctx, o.Request)
		if err != nil || got != o {
			t.Fatal("lost local order", err)
		}
		must(t, c.Current(ctx, o))
		_, sourceErr := c.Source(ctx, o)
		_, targetErr := c.Target(ctx, o)
		if (sourceErr == nil) == book.loc.Receiving || (targetErr == nil) != book.loc.Receiving {
			t.Fatal("role substitution")
		}
	}
	p.confirm(t)
	p.transfer(t, true, 0)
	// Rebuilding the destination trusts only the original parent binding.
	// The installed disk is never silently enrolled as a new source.
	for _, book := range []localBook{a, b} {
		c := book.open(t)
		must(t, c.Current(ctx, o))
		must(t, c.Remember(ctx, o))
		next := o
		next.Request = uuid.NewString()
		if c.Remember(ctx, next) == nil {
			t.Fatal("new order after transfer")
		}
	}
}

func TestStoppedCatalogRejectsAmbiguousEnrollment(t *testing.T) {
	p := permissionCase(t, "source")
	a, b := p.localBooks(t)
	for _, name := range []string{"empty", "limit", "duplicate", "no registration", "two roles", "source with prior", "other workload", "cpu", "bridge", "runtime", "other vault", "unbound registration", "wrong disk", "wrong prior", "invalid uid"} {
		t.Run(name, func(t *testing.T) {
			l, loc := a.ledger, a.loc
			switch name {
			case "no registration":
				loc.Source = Registration{}
			case "two roles":
				loc.Receiving = true
			case "source with prior":
				loc.Prior = &Retained{}
			case "other workload":
				loc.Workload = ""
			case "cpu":
				loc.Definition.cpu = "host-passthrough"
			case "bridge":
				loc.Approval.Bridge = "other"
			case "runtime":
				loc.Approval.RuntimeUID++
			case "other vault":
				l.Dir = b.ledger.Dir
			case "unbound registration":
				loc.Source.binding[0] ^= 1
			case "wrong disk":
				loc.Approval.RelativeDisk = "unapproved.raw"
			case "wrong prior":
				loc.Source = Registration{}
				loc.Receiving = true
				loc.Prior = &Retained{}
			case "invalid uid":
				loc.Approval.RuntimeUID = 0
			}
			entries := []StoppedLocation{loc}
			switch name {
			case "empty":
				entries = nil
			case "limit":
				entries = make([]StoppedLocation, 257)
			case "duplicate":
				entries = append(entries, loc)
			}
			if c, err := a.host.stoppedCatalog(l, 61002, entries); err != ErrTransfer || c != nil {
				t.Fatal("ambiguous mapping")
			}
		})
	}
}

func TestStoppedCatalogRequiresVacancyAndMatchingFence(t *testing.T) {
	p := permissionCase(t, "source")
	a, b := p.localBooks(t)
	o, ctx := p.source.Order, t.Context()
	c := a.open(t)
	bad := o
	// A structurally valid offer is insufficient when the fenced
	// transaction on disk is different.
	other := p.intent
	other.Transaction = uuid.NewString()
	var err error
	bad.Offer, err = p.src.d.offer(p.src.a, other, o.Offer.Manifest)
	must(t, err)
	if c.Remember(ctx, bad) == nil {
		t.Fatal("unfenced transaction")
	}
	if _, err := c.Resolve(ctx, bad.Request); err == nil {
		t.Fatal("unfenced order persisted")
	}
	for _, id := range []string{"", "../unknown", o.Request + "/extra", "00000000-0000-0000-0000-000000000000"} {
		bad = o
		bad.Request = id
		if _, err := c.Resolve(ctx, id); err == nil || c.Remember(ctx, bad) == nil {
			t.Fatal("noncanonical request")
		}
	}
	c = b.open(t)
	rawFile(t, p.dst.d.disk, p.dst.a)
	if c.Remember(ctx, o) == nil {
		t.Fatal("occupied slot")
	}
	if _, err := c.Resolve(ctx, o.Request); err == nil {
		t.Fatal("occupied destination persisted")
	}
	p.positions(t, "fenced", "")
}
