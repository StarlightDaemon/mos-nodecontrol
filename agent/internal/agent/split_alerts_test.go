package agent

import (
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/alerts"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
)

func alertsView(t *testing.T, cfg *config.Config) alerts.View {
	t.Helper()
	raw, err := local(t, cfg, http.MethodGet, "/alerts", nil)
	if err != nil {
		t.Fatal(err)
	}
	var v alerts.View
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return v
}

// watching turns "tell me when a paired server goes offline" on before the
// agent starts, as saving the settings on the page does.
func watching(t *testing.T) func(*config.Config) {
	return func(cfg *config.Config) {
		if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := alerts.Save(cfg.StateDir, alerts.Settings{Peers: true}); err != nil {
			t.Fatal(err)
		}
	}
}

// Two servers in two halves each, both watching. One becomes unreachable:
// the other sends one MOS notification and records it; when it is back, one
// more. The checks travel through the network halves only.
func TestSplitAlertWhenAPairedServerGoesOffline(t *testing.T) {
	lan := newMemLAN()
	a, b := startSplit(t, lan, 5, watching(t)), startSplit(t, lan, 6, watching(t))
	pairSplit(t, a, b)
	idB, _ := identity.Existing(b.cfg.StateDir)
	waitFor(t, "the paired server to be watched", func() bool {
		v := alertsView(t, a.cfg)
		return v.Settings.Peers && v.Watching == 1 && len(v.Active) == 0
	})
	lan.block(b.endpoint(), true)
	waitFor(t, "the offline notice", func() bool { ok, _ := a.noticed("is not answering"); return ok })
	v := alertsView(t, a.cfg)
	if len(v.Active) != 1 || v.Active[0].Key != "offline" || !v.Sender {
		t.Fatalf("view: %+v", v)
	}
	waitFor(t, "the alert in the activity record", func() bool {
		all := clusterActivity(t, a.cfg, "local")
		return strings.Contains(recorded(all.Nodes[0]), "alert-raised:server:server offline")
	})
	for _, e := range clusterActivity(t, a.cfg, "local").Nodes[0].Entries {
		if e.Kind == "alert-raised" && e.Subject != idB.Fingerprint {
			t.Fatalf("the alert is about %q", e.Subject)
		}
	}
	time.Sleep(300 * time.Millisecond) // several more rounds
	if _, n := a.noticed("answering"); n != 1 {
		t.Fatalf("%d notifications for one event", n)
	}

	lan.block(b.endpoint(), false)
	waitFor(t, "the recovery notice", func() bool { ok, _ := a.noticed("is answering again"); return ok })
	waitFor(t, "the alert to end", func() bool {
		all := clusterActivity(t, a.cfg, "local")
		return len(alertsView(t, a.cfg).Active) == 0 && strings.Contains(recorded(all.Nodes[0]), "alert-cleared:server:server offline")
	})
	if _, n := a.noticed("answering"); n != 2 {
		t.Fatalf("%d notifications for one outage", n)
	}
}

// With every alert off (the default) the agent asks nobody anything.
func TestSplitNoLivenessChecksByDefault(t *testing.T) {
	lan := newMemLAN()
	a, b := startSplit(t, lan, 5), startSplit(t, lan, 6)
	pairSplit(t, a, b)
	if v := alertsView(t, a.cfg); v.Settings.Any() || v.Watching != 0 || v.Sender {
		t.Fatalf("default view: %+v", v)
	}
	lan.block(b.endpoint(), true)
	time.Sleep(400 * time.Millisecond) // eight rounds, if there were any
	if _, n := a.noticed("answering"); n != 0 {
		t.Fatal("a notification was sent with alerts off")
	}
	if v := alertsView(t, a.cfg); v.Watching != 0 || len(v.Active) != 0 {
		t.Fatalf("view: %+v", v)
	}
}

// Three servers, all watching, one goes away: the server with the lower
// node ID of the two that are left sends the notice, the other stays quiet.
//
// The test waits for the state it needs instead of trusting that things are
// quick (it used to fail now and then on a busy machine):
//
//   - Which server goes away. Node IDs are random. The one with the highest
//     ID is taken offline, the lowest of the three is the sender and the
//     middle one must stay quiet. The middle server answers "I would not
//     send" only once it has reached the lowest one and learned that it sends
//     notices, which is exactly what keeps it quiet later. With another
//     server taken away, that answer could be owed to that server alone.
//   - Notices from the pairing itself. These agents check each other every
//     50 ms, not every minute. A server that has just approved a pairing can
//     therefore miss the other one three times before that one has finished
//     the pairing, and correctly says "not answering" and then "answering
//     again". Two things follow. A second notice about the same server
//     within the hour is held back by the cool-down, so the sender must not
//     have said anything about the server that will go away: the sender is
//     therefore the one that asks for both pairings, which makes it the last
//     to enrol and never the one that misses. And such notices from the
//     other two are about the pairing, not about this test: the test waits
//     until nothing is raised any more and counts what is sent from then on.
func TestSplitOnlyOneServerSendsTheNotice(t *testing.T) {
	lan := newMemLAN()
	nodes := []*splitNode{startSplit(t, lan, 5, watching(t)), startSplit(t, lan, 6, watching(t)), startSplit(t, lan, 7, watching(t))}
	all := append([]*splitNode{}, nodes...)
	waitFor(t, "every server to have its identity", func() bool {
		for _, n := range all {
			if _, err := identity.Existing(n.cfg.StateDir); err != nil {
				return false
			}
		}
		return true
	})
	sort.Slice(nodes, func(i, j int) bool { return nodeID(t, nodes[i].cfg) < nodeID(t, nodes[j].cfg) })
	sender, quiet, gone := nodes[0], nodes[1], nodes[2]
	pairSplit(t, sender, quiet)
	pairSplit(t, sender, gone)
	// With introductions off, two direct links authorize no third link.
	if peers, err := federation.Peers(quiet.cfg.StateDir); err != nil || len(peers) != 1 {
		t.Fatal("an unapproved link was created", err)
	}
	pairSplit(t, quiet, gone)
	// Every server has both others in its registry and checks them, so from
	// here on every check between any two is answered.
	waitFor(t, "all three to be linked and watched", func() bool {
		return alertsView(t, sender.cfg).Watching == 2 && alertsView(t, quiet.cfg).Watching == 2 && alertsView(t, gone.cfg).Watching == 2
	})
	waitFor(t, "the two that stay to agree who would send", func() bool {
		return alertsView(t, sender.cfg).Sender && !alertsView(t, quiet.cfg).Sender
	})
	goneID, err := identity.Existing(gone.cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	// What a server sent and recorded so far: its notices about a server
	// answering or not, and its recorded alerts about the one that will go.
	type sent struct{ notices, raised int }
	count := func(n *splitNode) sent {
		_, notices := n.noticed("answering")
		raised := 0
		for _, e := range clusterActivity(t, n.cfg, "local").Nodes[0].Entries {
			if e.Kind == "alert-raised" && e.Subject == goneID.Fingerprint {
				raised++
			}
		}
		return sent{notices, raised}
	}
	// Settled: nothing is raised on any of the three (a server that was
	// called offline during the pairing has been called back), and the
	// counts stay the same over several looks, so a notice that was on its
	// way to this test's stand-in for MOS has arrived.
	before := map[*splitNode]sent{}
	same := 0
	waitFor(t, "the notices from the pairing to end", func() bool {
		for _, n := range all {
			if len(alertsView(t, n.cfg).Active) != 0 {
				same = 0
				return false
			}
		}
		now := map[*splitNode]sent{sender: count(sender), quiet: count(quiet)}
		if now[sender] == before[sender] && now[quiet] == before[quiet] {
			same++
		} else {
			before, same = now, 0
		}
		return same >= 5
	})

	if before[sender].raised != 0 {
		t.Fatalf("the sender already recorded %d alerts about the server that will go away, so the cool-down would hold its notice back; the pairing order should have prevented that", before[sender].raised)
	}

	lan.block(gone.endpoint(), true)
	waitFor(t, "the offline notice", func() bool { return count(sender).notices > before[sender].notices })
	waitFor(t, "the other server to see it offline too", func() bool { return len(alertsView(t, quiet.cfg).Active) == 1 })
	time.Sleep(300 * time.Millisecond)
	report := func() {
		role := map[*splitNode]string{sender: "sender", quiet: "quiet", gone: "gone"}
		for i, n := range all {
			n.mu.Lock()
			t.Logf("server %d by address (%s) sent %q", i+1, role[n], n.notices)
			n.mu.Unlock()
		}
	}
	if got := count(quiet); got != before[quiet] {
		report()
		t.Fatalf("both servers sent a notice: the quiet one sent %d and recorded %d", got.notices-before[quiet].notices, got.raised-before[quiet].raised)
	}
	if got := count(sender); got.notices-before[sender].notices != 1 || got.raised-before[sender].raised != 1 {
		report()
		t.Fatalf("the sender sent %d notices and recorded %d alerts", got.notices-before[sender].notices, got.raised-before[sender].raised)
	}
	if ok, _ := sender.noticed("is not answering"); !ok {
		t.Fatal("the sender's notice is not the offline notice")
	}
}
