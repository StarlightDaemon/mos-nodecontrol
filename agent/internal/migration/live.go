package migration

import (
	"encoding/hex"
	"sync/atomic"

	"github.com/google/uuid"
)

// A live handover has no stopped archive. Its separate record version
// prevents an older binary from interpreting an in-flight process as an
// idle owner. The lock floor covers both current and preceding decisions.
const (
	vmLiveVersion = 4
	// Keep the original direct-to-direct encoding. A reader that cannot
	// check both storage choices must reject either protected variant.
	vmLiveUpgradeVersion   = 9
	vmLiveProtectedVersion = 10
	liveSending            = "live-sending"
	liveIncoming           = "live-incoming"
	liveReceiving          = "live-receiving"
	liveCancelled          = "live-cancelled"
	livePaused             = "live-paused"
	liveSent               = "live-sent"
	liveAccepted           = "live-accepted"
	liveResuming           = "live-resuming"
)

// LivePlan names the exact, independently reviewed migration. Review
// must cover both definitions, the mapped storage, CPU and transport.
// This protocol is only for a full replica on independent local storage.
// Shared writers need a separately qualified storage fence.
type LivePlan struct {
	Transaction, Workload, Source, Destination string
	Epoch                                      uint64
	Review                                     [32]byte
	Layout                                     [32]byte
	Bytes                                      uint64
	Previous                                   string // digest required for a direct return
	SourceEncrypted                            bool   `json:",omitempty"`
	DestinationEncrypted                       bool   `json:",omitempty"`
}

func (p LivePlan) valid() bool {
	return p.Review != ([32]byte{}) && p.validIntent()
}

func (p LivePlan) validIntent() bool {
	return validID(p.Transaction) && validID(p.Workload) && validID(p.Source) && validID(p.Destination) &&
		p.Source != p.Destination && p.Epoch > 1 &&
		p.Layout != ([32]byte{}) && p.Bytes >= 512 && p.Bytes < 1<<53 && p.Bytes%512 == 0 &&
		(!p.SourceEncrypted || p.DestinationEncrypted) &&
		(p.Previous == "" || p.Epoch > 2 && validVMBinding(p.Previous))
}

// MatchesStorage compares the independent local approval for the role.
// A live copy includes memory and a full, separately registered replica.
func (p LivePlan) MatchesStorage(source, encrypted bool) bool {
	if p.SourceEncrypted && !p.DestinationEncrypted {
		return false
	}
	if source {
		return p.SourceEncrypted == encrypted
	}
	return p.DestinationEncrypted == encrypted
}

func (p LivePlan) recordVersion() int {
	if p.SourceEncrypted {
		return vmLiveProtectedVersion
	}
	if p.DestinationEncrypted {
		return vmLiveUpgradeVersion
	}
	return vmLiveVersion
}

func (p LivePlan) reversesStorage(old LivePlan) bool {
	return p.SourceEncrypted == old.DestinationEncrypted && p.DestinationEncrypted == old.SourceEncrypted
}

type liveReceipt struct {
	Plan     LivePlan
	Session  string // fresh source attempt, even for the same plan
	Slot     string // durable destination reservation
	Image    string // verified paused state and final disk checkpoint
	Decision string // issued only with a durable source relinquishment
}

func (r liveReceipt) offer() liveReceipt  { return liveReceipt{Plan: r.Plan, Session: r.Session} }
func (r liveReceipt) slot() liveReceipt   { r.Image = ""; r.Decision = ""; return r }
func (r liveReceipt) paused() liveReceipt { r.Decision = ""; return r }
func (r liveReceipt) validOffer() bool    { return r.Plan.valid() && validID(r.Session) }
func (r liveReceipt) validSlot() bool     { return r.validOffer() && validID(r.Slot) }
func (r liveReceipt) validPause() bool    { return r.validSlot() && validVMBinding(r.Image) }
func (r liveReceipt) validGrant() bool    { return r.validPause() && validID(r.Decision) }

type liveRecord struct {
	Receipt   liveReceipt
	Watch     uint64 // initial running revision on the source
	Native    string // exact paused invocation on the destination
	Confirmed bool   // running acknowledgement received by the old owner
	Prior     string // previous receipt and retained local registration
	Declined  bool   `json:",omitempty"` // verified destination reply before dispatch
}

func (a authority) liveVersion() bool {
	return a.Live != (liveRecord{}) || a.Origin != (liveReceipt{})
}

// The previous ownership decision survives a cancelled pre-copy. A
// live arrival never masquerades as a stopped transfer on a later move.
func (a authority) verifiedOwner() bool {
	if a.Epoch == 1 {
		return a.Transfer == (Grant{}) && a.Origin == (liveReceipt{})
	}
	if a.Origin != (liveReceipt{}) {
		p := a.Origin.Plan
		return a.Transfer == (Grant{}) && a.Origin.validGrant() && p.Workload == a.Workload && p.Epoch == a.Epoch && p.Destination == a.Node
	}
	g := a.Transfer
	return g.VM && g.KeepStopped && g.valid() && g.Workload == a.Workload && g.Epoch == a.Epoch && g.Destination == a.Node
}

func (a authority) validLive() bool {
	if a.ActivationConfirmed || a.RetainedRemoved || a.VMReturn != "" {
		return false
	}
	l := a.Live
	r := l.Receipt
	p := r.Plan
	if l.Declined {
		// The offer and cancellation each advance one revision. An exit
		// can follow. A dispatch cannot be hidden in this sequence.
		steps := uint64(2)
		if a.VMExited {
			steps++
		}
		return a.Phase == "owner" && a.verifiedOwner() && a.VMAdmitted && !l.Confirmed && l.Native == "" && l.Prior == "" &&
			l.Watch > 0 && l.Watch < a.VMRevision && a.VMRevision-l.Watch == steps &&
			r.validSlot() && r == r.slot() && p.Source == a.Node && p.Workload == a.Workload &&
			p.Epoch-1 == a.Epoch && a.returnPlan(p)
	}
	if a.Phase == "owner" {
		return a.Live == (liveRecord{}) && a.verifiedOwner()
	}
	if !r.validOffer() || p.Workload != a.Workload {
		return false
	}
	if a.Phase == liveSending {
		// The offer, dispatch and exit each advance the revision once.
		// Losing the slot must never make a submitted copy look unsent.
		steps := uint64(1)
		if r.Slot != "" {
			steps++
		}
		if a.VMExited {
			steps++
		}
		return p.Source == a.Node && p.Epoch-1 == a.Epoch && a.verifiedOwner() &&
			l.Prior == "" && a.returnPlan(p) &&
			a.VMAdmitted && l.Watch > 0 && l.Watch < a.VMRevision && a.VMRevision-l.Watch == steps &&
			!l.Confirmed && l.Native == "" &&
			(r.Slot == "" || r.validSlot()) && r == r.slot()
	}
	if a.VMRun != "" || l.Watch != 0 || a.Origin != (liveReceipt{}) || a.Transfer != (Grant{}) || !r.validSlot() || a.Epoch != p.Epoch {
		return false
	}
	if a.Phase == liveSent {
		return p.Source == a.Node && l.Native == "" && l.Prior == "" && r.validGrant()
	}
	if p.Destination != a.Node || l.Confirmed || (p.Previous == "") != (l.Prior == "") ||
		(l.Prior != "" && !validVMBinding(l.Prior)) {
		return false
	}
	switch a.Phase {
	case liveIncoming, liveCancelled:
		return l.Native == "" && r == r.slot()
	case liveReceiving:
		return validVMBinding(l.Native) && r == r.slot()
	case livePaused:
		return validVMBinding(l.Native) && r.validPause() && r.Decision == ""
	case liveAccepted, liveResuming:
		return validVMBinding(l.Native) && r.validGrant()
	}
	return false
}

func (a authority) matchesWatch(run VMRun) bool {
	if (a.Phase != "owner" && a.Phase != liveSending) || run.Revision == 0 || run.Revision > a.VMRevision {
		return false
	}
	// The original process can outlive multiple cancelled copies. Only
	// exit evidence can survive these revisions, never start permission.
	// The exact local attempt, boot binding and epoch must still match.
	run.Revision = a.VMRevision
	return a.run() == run
}

// Keep the field names distinct too. Identical underlying structs would
// allow an explicit conversion between cancellation and reservation or
// between an ownership grant and evidence of a running VM.
// Each message is a different local type. The authenticated reply channel
// recovers durable messages only. LiveStream stays with the native job.
// No generic start/stop Grant is accepted here.
type LiveOffer struct{ offered liveReceipt }
type LiveSlot struct{ r liveReceipt }
type LiveStream struct {
	r    liveReceipt
	used *atomic.Bool // All local copies share one attempt, including a failed connection.
}

func newLiveStream(r liveReceipt) LiveStream { return LiveStream{r, new(atomic.Bool)} }

func (s LiveStream) take() bool {
	return s.used != nil && s.used.CompareAndSwap(false, true) && s.r.validSlot() && s.r == s.r.slot()
}

// Discard closes the one-use attempt when local setup fails before
// SendLiveData. Only a new reviewed handover can supply a new dispatch.
func (s LiveStream) Discard() {
	if s.used != nil {
		s.used.Store(true)
	}
}

type LivePause struct{ paused liveReceipt }
type LiveGrant struct{ granted liveReceipt }
type LiveRunning struct{ active liveReceipt }
type LiveCancellation struct{ cancelled liveReceipt }

func (v VMGuard) liveEdit(fn func(*authority) error) error {
	w := v.writer()
	w.try = true
	return w.edit(v.id, fn)
}

func nextLiveID() (string, error) {
	x, err := uuid.NewRandom()
	if err != nil {
		return "", ErrAuthority
	}
	return x.String(), nil
}

func liveDigest(d [32]byte) string { return hex.EncodeToString(d[:]) }

// These values are local protocol state. Keep identifiers and disk
// commitments out of diagnostics, even in verbose formatting.
func (LivePlan) String() string             { return "[private VM handover]" }
func (x LivePlan) GoString() string         { return x.String() }
func (LiveOffer) String() string            { return "[private VM handover]" }
func (x LiveOffer) GoString() string        { return x.String() }
func (LiveSlot) String() string             { return "[private VM handover]" }
func (x LiveSlot) GoString() string         { return x.String() }
func (LiveStream) String() string           { return "[private VM handover]" }
func (x LiveStream) GoString() string       { return x.String() }
func (LivePause) String() string            { return "[private VM handover]" }
func (x LivePause) GoString() string        { return x.String() }
func (LiveGrant) String() string            { return "[private VM handover]" }
func (x LiveGrant) GoString() string        { return x.String() }
func (LiveRunning) String() string          { return "[private VM handover]" }
func (x LiveRunning) GoString() string      { return x.String() }
func (LiveCancellation) String() string     { return "[private VM handover]" }
func (x LiveCancellation) GoString() string { return x.String() }
