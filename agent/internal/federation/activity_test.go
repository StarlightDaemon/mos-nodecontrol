package federation

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
)

func withActivity(n *lanNode) *audit.Log {
	log := audit.New(n.name)
	n.view.Activity = func(epoch string, since uint64) audit.Answer { return log.Since(epoch, since, 0) }
	n.view.Audit = log.Add
	return log
}

func activityOf(t *testing.T, all ClusterActivity, n *lanNode) NodeActivity {
	t.Helper()
	for _, row := range all.Nodes {
		if row.NodeID == n.id.NodeID {
			return row
		}
	}
	t.Fatalf("no row for %s in %+v", n.name, all.Nodes)
	return NodeActivity{}
}

func kindsOf(row NodeActivity) string {
	var out []string
	for _, e := range row.Entries {
		out = append(out, e.Kind)
	}
	return strings.Join(out, " ")
}

// Every server keeps its own record; a page on one server reads the others'
// over the enrolled route. A server that runs an older version, or does not
// answer, is shown as such, never as "nothing happened".
func TestActivityAcrossPairedServers(t *testing.T) {
	l := newLAN()
	a, b, old := newLANNode(t, l, "nas-a", 5), newLANNode(t, l, "nas-b", 6), newLANNode(t, l, "nas-old", 7)
	withActivity(a)
	logB := withActivity(b)
	a.start()
	b.start()
	old.start() // has no record, like 0.9.14
	pair(t, a, b)
	pair(t, a, old)
	allowInventory(t, a, b, old)
	eventually(t, "introductions to settle", func() bool { return linked(b, old) })

	all := a.view.ClusterActivity(bg, "", false)
	if len(all.Nodes) != 3 || !all.Nodes[0].Local || all.Nodes[0].NodeID != a.id.NodeID {
		t.Fatalf("rows: %+v", all.Nodes)
	}
	mine := activityOf(t, all, a)
	if kindsOf(mine) != "pairing-requested pairing-requested" || mine.Entries[0].Subject != b.id.Fingerprint || mine.Entries[0].Actor != audit.Administrator || !mine.Full || mine.Persistent {
		t.Fatalf("local record: %+v", mine)
	}
	theirs := activityOf(t, all, b)
	if !theirs.Reachable || !theirs.Supported || theirs.Local || theirs.Hostname != "nas-b" || kindsOf(theirs) != "pairing-approved" || theirs.Entries[0].Subject != a.id.Fingerprint {
		t.Fatalf("paired server's record: %+v", theirs)
	}
	older := activityOf(t, all, old)
	if !older.Reachable || older.Supported || len(older.Entries) != 0 {
		t.Fatalf("older server: %+v", older)
	}
	// Only the reviewed fields travel.
	status, raw := rawCall(t, a, b, http.MethodGet, "/v1/activity", nil)
	var wire map[string]any
	if status != http.StatusOK || json.Unmarshal(raw, &wire) != nil {
		t.Fatal(status, string(raw))
	}
	for name := range wire {
		if !map[string]bool{"node_id": true, "hostname": true, "reachable": true, "supported": true, "epoch": true, "persistent": true, "full": true, "entries": true, "next": true}[name] {
			t.Errorf("unreviewed field %q in /v1/activity", name)
		}
	}
	for _, forbidden := range []string{"10.0.0.", "/mnt", "endpoint", "token", "user"} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("/v1/activity contains %q: %s", forbidden, raw)
		}
	}
	// A server that is not paired gets nothing.
	stranger := newLANNode(t, l, "stranger", 9)
	if status, _ := rawCall(t, stranger, b, http.MethodGet, "/v1/activity", nil); status != http.StatusForbidden {
		t.Fatalf("an unenrolled server read the record: %d", status)
	}
	if status, _ := rawCall(t, a, b, http.MethodGet, "/v1/activity?since=abc", nil); status != http.StatusBadRequest {
		t.Fatalf("malformed cursor: %d", status)
	}

	// With the cursor only new entries come back.
	next := a.view.ClusterActivity(bg, all.Cursor, false)
	if row := activityOf(t, next, b); row.Full || len(row.Entries) != 0 {
		t.Fatalf("nothing new expected: %+v", row)
	}
	if err := b.view.Pair.SetLocked(bg, true); err != nil {
		t.Fatal(err)
	}
	next = a.view.ClusterActivity(bg, next.Cursor, false)
	if row := activityOf(t, next, b); row.Full || kindsOf(row) != "pairing-locked" {
		t.Fatalf("delta: %+v", row)
	}
	// Local only asks nobody.
	before := l.dials.Load()
	if only := a.view.ClusterActivity(bg, "", true); len(only.Nodes) != 1 || l.dials.Load() != before {
		t.Fatalf("local scope asked the network: %+v", only.Nodes)
	}

	// What a paired server sends is checked against the vocabulary and capped.
	for i := 0; i < audit.MaxAnswer+50; i++ {
		logB.Add(audit.PairingLocked, audit.Administrator, "", "")
	}
	b.view.Activity = func(epoch string, since uint64) audit.Answer {
		entries := []audit.Entry{
			{Seq: 1, Time: "2026-12-05T10:00:00Z", Kind: "root-shell", Actor: audit.Administrator},
			{Seq: 2, Time: "yesterday", Kind: audit.PairingLocked, Actor: audit.Administrator},
			{Seq: 3, Time: "2026-12-05T10:00:00Z", Kind: audit.PeerRemoved, Actor: "mallory", Subject: a.id.Fingerprint},
			{Seq: 4, Time: "2026-12-05T10:00:00Z", Kind: audit.PeerRemoved, Actor: audit.Peer, Subject: "/etc/shadow", Detail: "<img src=x>"},
		}
		for i := 0; i < 2*audit.MaxAnswer; i++ {
			entries = append(entries, audit.Entry{Seq: uint64(10 + i), Time: "2026-12-05T10:00:00Z", Kind: audit.PairingLocked, Actor: audit.Administrator})
		}
		return audit.Answer{Epoch: strings.Repeat("e", 500) + "<b>", Entries: entries, Full: true}
	}
	hostile := activityOf(t, a.view.ClusterActivity(bg, "", false), b)
	if len(hostile.Entries) > audit.MaxAnswer || len(hostile.Epoch) > 64 || strings.ContainsAny(hostile.Epoch, "<>") {
		t.Fatalf("not bounded: %d entries, epoch %d bytes", len(hostile.Entries), len(hostile.Epoch))
	}
	for _, e := range hostile.Entries {
		if e.Kind == "root-shell" || e.Actor == "mallory" || e.Time == "yesterday" || strings.Contains(e.Subject+e.Detail, "/etc") || strings.Contains(e.Detail, "<") {
			t.Fatalf("kept %+v", e)
		}
	}

	// A server that does not answer is marked, and its place is kept.
	cursor := a.view.ClusterActivity(bg, "", false).Cursor
	b.stop()
	gone := a.view.ClusterActivity(bg, cursor, false)
	if row := activityOf(t, gone, b); row.Reachable || len(row.Entries) != 0 {
		t.Fatalf("stopped server: %+v", row)
	}
	if fmt.Sprint(decodeCursor(gone.Cursor)[b.id.NodeID]) != fmt.Sprint(decodeCursor(cursor)[b.id.NodeID]) {
		t.Fatal("the cursor for the missing server was dropped")
	}
}

// Declining, cancelling and a refused introduction are recorded too.
func TestPairingOutcomesAreRecorded(t *testing.T) {
	l := newLAN()
	a, b, c := newLANNode(t, l, "nas-a", 5), newLANNode(t, l, "nas-b", 6), newLANNode(t, l, "nas-c", 7)
	logA, logB, logC := withActivity(a), withActivity(b), withActivity(c)
	a.start()
	b.start()
	c.start()
	record := func(log *audit.Log) string {
		var out []string
		for _, e := range log.Since("", 0, 0).Entries {
			out = append(out, e.Kind+":"+e.Actor+":"+e.Detail)
		}
		return strings.Join(out, " ")
	}
	a.request(b)
	if err := b.view.Pair.Decline(b.waiting()[0].ID); err != nil {
		t.Fatal(err)
	}
	out := a.request(b)
	eventually(t, "the second request", func() bool { return len(b.waiting()) == 1 })
	if err := a.view.Pair.Cancel(bg, out.ID); err != nil {
		t.Fatal(err)
	}
	if got := record(logB); got != "pairing-declined:administrator:" {
		t.Fatalf("b: %s", got)
	}
	if got := record(logA); got != "pairing-requested:administrator: pairing-requested:administrator: pairing-cancelled:administrator:" {
		t.Fatalf("a: %s", got)
	}
	// c refuses introductions: pairing a-b, then a-c, makes a offer b to c.
	c.view.Pair.AcceptIntroductions = false
	// Keep C's window open to test the introduction refusal itself. Without
	// this other pending request C would already be closed after pairing.
	c.request(newLANNode(t, l, "nas-d", 8).start())
	eventually(t, "the cancelled request to clear", func() bool { return len(b.waiting()) == 0 })
	pair(t, a, b)
	pair(t, a, c)
	// This test reads the local audit log. Granting inventory to all visible
	// links here can race the removal of B's provisional introduction to C.
	eventually(t, "the refusal and its delivery to the other member", func() bool {
		return strings.Contains(record(logC), "introduction-refused:peer:introductions off") &&
			a.said(c.name+" did not accept an automatic link") &&
			b.said(c.name+" is in this cluster but did not accept an automatic link")
	})
	if !linked(a, b) || !linked(a, c) {
		t.Fatal("a direct link was lost with the introduction")
	}
	for node, count := range map[*lanNode]int{a: 2, b: 1, c: 1} {
		links, err := ReviewAccess(node.dir)
		if err != nil || len(links) != count {
			t.Fatalf("unexpected links after refusal on %s", node.name)
		}
		for _, link := range links {
			if link.Allow != (Permissions{}) {
				t.Fatal("an introduction changed default permissions")
			}
		}
	}
	for _, e := range logC.Since("", 0, 0).Entries {
		if e.Kind == audit.IntroductionRefused && e.Subject != b.id.Fingerprint {
			t.Fatalf("refused introduction names %q", e.Subject)
		}
	}
}
