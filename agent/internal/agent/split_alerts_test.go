package agent

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/alerts"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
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
// Each learns through its network half that the other one sends notices.
func TestSplitOnlyOneServerSendsTheNotice(t *testing.T) {
	lan := newMemLAN()
	a, b, c := startSplit(t, lan, 5, watching(t)), startSplit(t, lan, 6, watching(t)), startSplit(t, lan, 7, watching(t))
	pairSplit(t, a, b)
	pairSplit(t, a, c)
	waitFor(t, "all three to be linked and watched", func() bool {
		return alertsView(t, a.cfg).Watching == 2 && alertsView(t, b.cfg).Watching == 2 && alertsView(t, c.cfg).Watching == 2
	})
	sender, quiet := a, b
	if nodeID(t, b.cfg) < nodeID(t, a.cfg) {
		sender, quiet = b, a
	}
	waitFor(t, "the two to agree who would send", func() bool {
		return alertsView(t, sender.cfg).Sender && !alertsView(t, quiet.cfg).Sender || nodeID(t, c.cfg) < nodeID(t, sender.cfg)
	})
	lan.block(c.endpoint(), true)
	waitFor(t, "the offline notice", func() bool { ok, _ := sender.noticed("is not answering"); return ok })
	waitFor(t, "the other server to see it offline too", func() bool { return len(alertsView(t, quiet.cfg).Active) == 1 })
	time.Sleep(300 * time.Millisecond)
	if _, n := quiet.noticed("answering"); n != 0 {
		t.Fatal("both servers sent a notice")
	}
	if _, n := sender.noticed("answering"); n != 1 {
		t.Fatalf("the sender sent %d notices", n)
	}
}
