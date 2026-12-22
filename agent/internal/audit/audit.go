// Package audit keeps this server's activity record: security actions
// (pairing, removal, lock, workload controls, profiles) and task outcomes.
//
// The record lives in the task database on the selected pool. Without a pool
// it is kept in memory only and says so. It is bounded: 90 days or 10,000
// rows, whichever is smaller (DECISIONS D-027).
package audit

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Limits of the record.
const (
	MaxRows    = 10000
	MaxAge     = 90 * 24 * time.Hour
	MemoryRows = 1000 // without a pool
	// MaxAnswer is the most entries one answer carries.
	MaxAnswer = 500
	maxDetail = 120
)

// Kinds of entries. The list is closed: Add ignores anything else, so a new
// kind is always a reviewed change here.
const (
	PairingRequested    = "pairing-requested"
	PairingApproved     = "pairing-approved"
	PairingDeclined     = "pairing-declined"
	PairingCancelled    = "pairing-cancelled"
	PeerAdded           = "peer-added"
	PeerRemoved         = "peer-removed"
	PeerAccess          = "peer-access"
	PairingLocked       = "pairing-locked"
	PairingUnlocked     = "pairing-unlocked"
	IntroductionRefused = "introduction-refused"
	ControlsEnabled     = "controls-enabled"
	ControlsDisabled    = "controls-disabled"
	ProfileApproved     = "profile-approved"
	NetworkMapping      = "network-mapping"
	StorageMapping      = "storage-mapping"
	HostChange          = "host-change"
	ReturnRoute         = "return-route"
	AddressChanged      = "address-changed"
	AlertRaised         = "alert-raised"
	AlertCleared        = "alert-cleared"
	// AlertSettings: the notification settings were saved with a change.
	// PairingAutoLock: the automatic pairing lock was turned on, changed or
	// turned off. The lock itself, when it happens, is PairingLocked with the
	// actor Server.
	AlertSettings   = "alert-settings"
	PairingAutoLock = "pairing-autolock"
	// ControlRefused: a control message in a paired server's name was
	// refused because it was unsigned or wrongly signed (D-041). Written by
	// the root process, at most once an hour for each server and reason.
	// ControlUnsigned: an unsigned control message was taken in the name of
	// a server that has never signed; at most once a day for each server.
	ControlRefused  = "control-refused"
	ControlUnsigned = "control-unsigned"
	Task            = "task"
	// RemovalSuggested: a linked server said it removed its link to a
	// server that is linked here too (D-066); Subject is that server's
	// fingerprint, Detail the sender's. RemovalDismissed: an administrator
	// dismissed such a suggestion. Neither removes anything.
	RemovalSuggested = "removal-suggested"
	RemovalDismissed = "removal-dismissed"
	// TagsChanged: an administrator changed this server's placement tags;
	// Detail lists them or says "none". RuleChanged: an administrator
	// changed a workload's placement rule; Subject is the workload
	// ("kind/name"), Detail the rule in fixed words (D-067).
	TagsChanged = "tags-changed"
	RuleChanged = "rule-changed"
	// Remote maintenance (D-069). RemoteAllowed: an administrator changed
	// which remote actions this server takes (Detail in fixed words).
	// RemoteSent: an administrator here sent one to a linked server
	// (Subject: its node ID; Detail: action and outcome). RemoteReceived: a
	// linked server asked this server for one, or this server handed it to
	// MOS (Subject: the sender's node ID).
	RemoteAllowed  = "remote-allowed"
	RemoteSent     = "remote-sent"
	RemoteReceived = "remote-received"
	// WakeSent: an administrator sent a Wake-on-LAN packet to a linked
	// server (Subject: its node ID; D-071).
	WakeSent = "wake-sent"
	// DeployAllowed, DeploySent, DeployReceived: Compose deploys between
	// linked servers (D-073). Subject: the other server's node ID.
	DeployAllowed  = "deploy-allowed"
	DeploySent     = "deploy-sent"
	DeployReceived = "deploy-received"
	// TerminalAllowed, TerminalSent, TerminalReceived: the cluster
	// terminal's read-only commands (D-074). Subject: the other server.
	TerminalAllowed  = "terminal-allowed"
	TerminalSent     = "terminal-sent"
	TerminalReceived = "terminal-received"
	// CommandSent: an administrator here asked a linked server for a
	// workload or maintenance action through this server's page (Subject:
	// that server's node ID; Detail: the operation, the workload and
	// whether the server took it). CommandReceived: a linked server asked
	// this server for one and a task was recorded (Subject: the asking
	// server's node ID). The task's own entries follow under Task (OL-084).
	CommandSent     = "command-sent"
	CommandReceived = "command-received"
)

var kinds = map[string]bool{PairingRequested: true, PairingApproved: true, PairingDeclined: true, PairingCancelled: true,
	PeerAdded: true, PeerRemoved: true, PeerAccess: true, PairingLocked: true, PairingUnlocked: true, IntroductionRefused: true,
	ControlsEnabled: true, ControlsDisabled: true, ProfileApproved: true, NetworkMapping: true, StorageMapping: true, HostChange: true, ReturnRoute: true, AddressChanged: true,
	AlertRaised: true, AlertCleared: true, AlertSettings: true, PairingAutoLock: true, ControlRefused: true, ControlUnsigned: true, Task: true,
	RemovalSuggested: true, RemovalDismissed: true, TagsChanged: true, RuleChanged: true,
	RemoteAllowed: true, RemoteSent: true, RemoteReceived: true, WakeSent: true, DeployAllowed: true, DeploySent: true, DeployReceived: true, TerminalAllowed: true, TerminalSent: true, TerminalReceived: true,
	CommandSent: true, CommandReceived: true}

// Actors. An entry never names a MOS user: the record says an administrator
// acted on this server, not which account (DECISIONS D-027).
const (
	Administrator = "administrator" // through the MOS page, with an administrator session
	Console       = "console"       // through the local console command
	Server        = "server"        // this server itself
	Peer          = "peer"          // a paired server; Subject or Detail says which
)

var actors = map[string]bool{Administrator: true, Console: true, Server: true, Peer: true}

// Entry is one line of the record. Every field is from a fixed vocabulary or
// an identifier: no addresses, paths, host names or free text.
type Entry struct {
	Seq  uint64 `json:"seq"`
	Time string `json:"time"` // RFC 3339, UTC, whole seconds
	Kind string `json:"kind"`
	// Actor is one of the Actors above.
	Actor string `json:"actor"`
	// Subject is what the entry is about: a key fingerprint, a node ID, a
	// task ID or a workload reference such as "lxc/name".
	Subject string `json:"subject,omitempty"`
	// Detail is a short word or two from the code, never text from outside.
	Detail string `json:"detail,omitempty"`
}

// subjectPattern admits fingerprints, UUIDs, and "kind/name" workload
// references; detailPattern admits the code's own short notes.
var (
	subjectPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)
	detailPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._:,/+-]{0,119}$`)
)

// Clean returns e with fields that do not fit the vocabulary emptied, and
// false when the entry cannot be recorded at all.
func Clean(e Entry) (Entry, bool) {
	if !kinds[e.Kind] || !actors[e.Actor] {
		return e, false
	}
	if e.Subject != "" && (!subjectPattern.MatchString(e.Subject) || strings.Contains(e.Subject, "..") || strings.HasPrefix(e.Subject, "/")) {
		e.Subject = ""
	}
	if e.Detail != "" && !detailPattern.MatchString(e.Detail) {
		e.Detail = ""
	}
	return e, true
}

// Backend is durable storage for the record (the task database).
type Backend interface {
	AppendAudit(e Entry) error
	AuditSince(seq uint64, limit int) ([]Entry, error)
	// AuditTail returns the newest limit entries, oldest first.
	AuditTail(limit int) ([]Entry, error)
	PruneAudit(before time.Time, keep int) error
}

// Log is the record. It is safe for concurrent use.
type Log struct {
	Now func() time.Time

	mu      sync.Mutex
	run     string
	gen     int
	backend Backend
	mem     []Entry
	seq     uint64
	added   int
}

// New returns an in-memory record. run identifies this run of the agent.
func New(run string) *Log { return &Log{run: run, Now: time.Now} }

// Epoch names the sequence numbers currently in use. It changes when the
// agent restarts and when the record moves between memory and the pool, so a
// reader holding an older cursor starts again instead of skipping entries.
func (l *Log) Epoch() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.epoch()
}

func (l *Log) epoch() string { return fmt.Sprintf("%s-%d", l.run, l.gen) }

// Persistent reports whether entries are kept on the pool.
func (l *Log) Persistent() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.backend != nil
}

// Attach moves the record to durable storage: what was collected in memory
// is written there first, in order.
func (l *Log) Attach(b Backend) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.mem {
		_ = b.AppendAudit(e)
	}
	_ = b.PruneAudit(l.Now().Add(-MaxAge), MaxRows)
	l.backend, l.mem, l.seq = b, nil, 0
	l.gen++
}

// Detach returns to memory when the pool goes away.
func (l *Log) Detach() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.backend != nil {
		l.backend = nil
		l.gen++
	}
}

// Add records one entry. Entries outside the vocabulary are dropped.
func (l *Log) Add(kind, actor, subject, detail string) {
	l.addAt(time.Time{}, kind, actor, subject, detail)
}

// addAt records one entry with the given time (zero: now) and reports
// whether it was kept.
func (l *Log) addAt(at time.Time, kind, actor, subject, detail string) bool {
	if len(detail) > maxDetail {
		detail = detail[:maxDetail]
	}
	e, ok := Clean(Entry{Kind: kind, Actor: actor, Subject: subject, Detail: detail})
	if !ok {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if at.IsZero() {
		at = l.Now()
	}
	e.Time = at.UTC().Format(time.RFC3339)
	if l.backend != nil {
		if l.backend.AppendAudit(e) == nil {
			if l.added++; l.added%100 == 0 {
				_ = l.backend.PruneAudit(l.Now().Add(-MaxAge), MaxRows)
			}
			return true
		}
		// The pool refused the write: keep the entry in memory rather than
		// lose it; it is written when storage is attached again.
	}
	l.seq++
	e.Seq = l.seq
	l.mem = append(l.mem, e)
	if len(l.mem) > MemoryRows {
		l.mem = l.mem[len(l.mem)-MemoryRows:]
	}
	return true
}

// Answer is what a reader gets.
type Answer struct {
	Epoch string `json:"epoch"`
	// Persistent is false when the record is kept in memory only and is
	// lost when the agent restarts.
	Persistent bool `json:"persistent"`
	// Full means Entries is the newest part of the whole record, not only
	// what came after the reader's cursor.
	Full    bool    `json:"full"`
	Entries []Entry `json:"entries"`
	// Next is the cursor for the following request.
	Next uint64 `json:"next"`
	// More means the answer was cut at the limit.
	More bool `json:"more,omitempty"`
}

// Since returns entries after seq when epoch still names the current
// sequence, and the newest entries otherwise.
func (l *Log) Since(epoch string, seq uint64, limit int) Answer {
	if limit <= 0 || limit > MaxAnswer {
		limit = MaxAnswer
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := Answer{Epoch: l.epoch(), Persistent: l.backend != nil, Entries: []Entry{}, Next: seq}
	delta := epoch == out.Epoch
	if !delta {
		out.Full, out.Next = true, 0
	}
	var entries []Entry
	switch {
	case l.backend != nil && delta:
		entries, _ = l.backend.AuditSince(seq, limit+1)
	case l.backend != nil:
		entries, _ = l.backend.AuditTail(limit)
	case delta:
		for _, e := range l.mem {
			if e.Seq > seq {
				entries = append(entries, e)
			}
		}
	default:
		entries = l.mem
		if len(entries) > limit {
			entries = entries[len(entries)-limit:]
		}
	}
	if len(entries) > limit {
		entries, out.More = entries[:limit], true
	}
	out.Entries = append(out.Entries, entries...)
	if n := len(out.Entries); n > 0 {
		out.Next = out.Entries[n-1].Seq
	}
	return out
}
