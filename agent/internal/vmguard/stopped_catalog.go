package vmguard

import (
	"context"
	"path/filepath"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// StoppedLocation comes only from independent local enrollment. A source
// requires a reviewed disk registration. Receiving uses a separate, empty
// disk slot and can optionally bind the previous owner's retained disk.
type StoppedLocation struct {
	Workload   string       `json:"-"`
	Definition Definition   `json:"-"`
	Approval   Approval     `json:"-"`
	Source     Registration `json:"-"`
	Receiving  bool         `json:"-"`
	Prior      *Retained    `json:"-"`
}

func (StoppedLocation) String() string     { return "[private stopped VM location]" }
func (l StoppedLocation) GoString() string { return l.String() }

func (l StoppedLocation) clone() StoppedLocation {
	if l.Prior != nil {
		old := *l.Prior
		l.Prior = &old
	}
	return l
}

// StoppedCatalog cannot add an owner, approve a move or run a guest.
// Rebuild it from local enrollment on worker restart. Order files contain
// no paths, definitions or permission grants usable for a native start.
type StoppedCatalog struct {
	layout    catalog
	ledger    migration.Ledger
	base      string
	system    localSystem
	locations map[string]StoppedLocation
	bindings  map[string]Registration
}

func (StoppedCatalog) String() string     { return "[private stopped VM catalog]" }
func (c StoppedCatalog) GoString() string { return c.String() }

func NewStoppedCatalog(l migration.Ledger, gid uint32, entries []StoppedLocation) (*StoppedCatalog, error) {
	h, err := localLaunchHost()
	if err != nil {
		return nil, ErrTransfer
	}
	return h.stoppedCatalog(l, gid, entries)
}

func (h launchHost) stoppedCatalog(l migration.Ledger, gid uint32, entries []StoppedLocation) (*StoppedCatalog, error) {
	if len(entries) < 1 || len(entries) > 256 || !canonical(h.boot) || !canonical(l.Node) || !filepath.IsAbs(h.pools) || filepath.Clean(h.pools) != h.pools {
		return nil, ErrTransfer
	}
	c := &StoppedCatalog{ledger: l, base: h.pools, system: h.system, locations: make(map[string]StoppedLocation, len(entries)), bindings: make(map[string]Registration, len(entries))}
	guests := make(map[string]LaunchGuest, len(entries))
	for _, loc := range entries {
		a, d := loc.Approval, loc.Definition
		if !canonical(loc.Workload) || c.locations[loc.Workload].Workload != "" || guests[a.Name].Workload != "" ||
			d.HostCPU() || !d.approved(a) || filepath.Dir(a.Pool) != h.pools || a.Bridge != "" ||
			loc.Receiving != (loc.Source == (Registration{})) || !loc.Receiving && loc.Prior != nil {
			return nil, ErrTransfer
		}
		if prior := loc.Prior; prior != nil {
			old := prior.Approval
			if old.Pool != a.Pool || old.Encrypted != a.Encrypted || old.Protected != a.Protected || old.RuntimeUID != a.RuntimeUID ||
				old.Name != a.Name || old.UUID != a.UUID || old.Bytes != a.Bytes ||
				filepath.Dir(old.RelativeDisk) != filepath.Dir(a.RelativeDisk) || old.RelativeDisk == a.RelativeDisk ||
				prior.Definition.portable != d.portable || prior.Grant.Workload != loc.Workload || prior.Grant.Source != l.Node {
				return nil, ErrTransfer
			}
			observed, err := prior.Definition.inspect(old, h.system)
			if err != nil || prior.Registration.Check(observed) != nil {
				return nil, ErrTransfer
			}
		}
		// On restart the approved incoming file may already exist. Its
		// installation is checked separately by the native and ledger guards.
		binding, err := h.system.observe(d, a, loc.Receiving, nil)
		if err != nil || !loc.Receiving && loc.Source.Check(binding) != nil {
			return nil, ErrTransfer
		}
		guests[a.Name] = LaunchGuest{loc.Workload, a, binding}
		c.locations[loc.Workload] = loc.clone()
		c.bindings[loc.Workload] = binding
	}
	layout, err := layoutAt(h.boot, h.pools, l, gid, guests)
	if err != nil {
		return nil, ErrTransfer
	}
	v, err := h.system.openVault(layout, h.pools)
	if err != nil {
		return nil, ErrTransfer
	}
	defer v.dir.Close()
	layout.Authority = v.pin
	c.layout = layout
	return c, nil
}

type stoppedSelection struct {
	source   StoppedSource
	target   StoppedTarget
	endpoint stoppedEndpoint
}

func (c *StoppedCatalog) selectLocal(o StoppedOrder) (stoppedSelection, error) {
	g := o.Offer.Grant
	g.Digest = ""
	s, err := c.enrolled(g)
	if err != nil {
		return stoppedSelection{}, ErrTransfer
	}
	if _, err := s.endpoint.validate(o); err != nil {
		return stoppedSelection{}, ErrTransfer
	}
	return s, nil
}

func (c *StoppedCatalog) enrolled(g migration.Grant) (stoppedSelection, error) {
	var s stoppedSelection
	if c == nil {
		return s, ErrTransfer
	}
	loc, ok := c.locations[g.Workload]
	if !ok || !g.ValidVMIntent() || !canonical(g.Transaction) || !canonical(g.Source) || !canonical(g.Destination) ||
		g.ProtectedVM && !loc.Approval.Encrypted || !loc.Receiving && g.ProtectedVM != loc.Approval.Encrypted ||
		loc.Receiving && g.Destination != c.ledger.Node || !loc.Receiving && g.Source != c.ledger.Node {
		return s, ErrTransfer
	}
	if loc.Receiving {
		slot := Slot{c.bindings[g.Workload], loc.Definition, loc.Approval, c.system}
		s.target = StoppedTarget{slot, c.ledger, g, loc.clone().Prior}
		s.endpoint = s.target.endpoint()
	} else {
		s.source = StoppedSource{loc.Definition, loc.Approval, loc.Source, c.ledger, g, c.system}
		s.endpoint = s.source.endpoint()
	}
	return s, nil
}

// No ledger locks here. This check runs inside the transfer's native,
// staging and authority locks, including immediately before handover.
func (c *StoppedCatalog) lookup(ctx context.Context, request string) (StoppedOrder, stoppedSelection, error) {
	var empty StoppedOrder
	var none stoppedSelection
	if c == nil || ctx.Err() != nil || !canonical(request) || !c.layout.valid() {
		return empty, none, ErrTransfer
	}
	v, err := c.system.openVault(c.layout, c.base)
	if err != nil {
		return empty, none, ErrTransfer
	}
	defer v.dir.Close()
	o, err := c.readOrder(v.dir, request)
	if err != nil {
		return empty, none, ErrTransfer
	}
	s, err := c.selectLocal(o)
	if err != nil || ctx.Err() != nil {
		return empty, none, ErrTransfer
	}
	return o, s, nil
}

func (c *StoppedCatalog) Resolve(ctx context.Context, request string) (StoppedOrder, error) {
	o, _, err := c.lookup(ctx, request)
	return o, err
}

func (c *StoppedCatalog) Current(ctx context.Context, o StoppedOrder) error {
	got, err := c.Resolve(ctx, o.Request)
	if err != nil || got != o {
		return ErrTransfer
	}
	return nil
}

func (c *StoppedCatalog) Source(ctx context.Context, o StoppedOrder) (StoppedSource, error) {
	got, s, err := c.lookup(ctx, o.Request)
	if err != nil || got != o || !s.endpoint.sending {
		return StoppedSource{}, ErrTransfer
	}
	return s.source, nil
}

func (c *StoppedCatalog) Target(ctx context.Context, o StoppedOrder) (StoppedTarget, error) {
	got, s, err := c.lookup(ctx, o.Request)
	if err != nil || got != o || s.endpoint.sending {
		return StoppedTarget{}, ErrTransfer
	}
	return s.target, nil
}
