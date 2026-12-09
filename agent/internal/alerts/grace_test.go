package alerts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// coldStartGrace starts watching (agent start, or the notice just turned on) with
// b down from the first check, and runs minutes rounds on a only.
func coldStartGrace(t *testing.T, minutes int, answersAt int) (*server, *server) {
	t.Helper()
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	a, b := newServer(c, 1, Settings{Peers: true, Grace: true}), newServer(c, 2, Settings{Peers: true, Grace: true})
	for i := 1; i <= minutes; i++ {
		up := answersAt > 0 && i >= answersAt
		c.minute()
		a.e.Tick(nil, []Peer{{Fingerprint: pin(b), NodeID: b.id, Hostname: b.name, OK: up, Alerts: up}})
	}
	return a, b
}

// A paired server that is already down when watching begins (for example
// after a power cut that took two servers down and brought one back) is
// announced once, after the startup grace and not after three checks.
func TestGraceColdStartPeerReallyDown(t *testing.T) {
	grace := int(StartupGrace / time.Minute)
	a, _ := coldStartGrace(t, grace, 0)
	if len(a.notices) != 0 {
		t.Fatalf("notice within the startup grace: %v", a.notices)
	}
	a, _ = coldStartGrace(t, grace+1, 0)
	if len(a.notices) != 1 || !strings.Contains(a.notices[0], "nas-2 is not answering") {
		t.Fatalf("after the grace: %v", a.notices)
	}
	if !strings.Contains(a.notices[0], "11 checks in a row") {
		t.Fatalf("the notice does not say how long: %q", a.notices[0])
	}
	a, _ = coldStartGrace(t, 90, 0)
	if len(a.notices) != 1 {
		t.Fatalf("repeated: %v", a.notices)
	}
}

// A paired server that answers within the grace (the network was still
// coming up) raises nothing; after that, the usual three checks apply.
func TestGraceColdStartPeerAnswersWithinGrace(t *testing.T) {
	a, _ := coldStartGrace(t, 30, 8)
	if len(a.notices) != 0 || len(a.record) != 0 {
		t.Fatalf("false notice at start: %v %v", a.notices, a.record)
	}
	if got := a.e.View().Active; len(got) != 0 {
		t.Fatalf("active: %+v", got)
	}
}

// Without the choice, the rule of D-030 stays: three missed checks.
func TestColdStartWithoutGraceKeepsThreeChecks(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	a, b := newServer(c, 1, Settings{Peers: true}), newServer(c, 2, Settings{Peers: true})
	for i := 1; i <= Misses; i++ {
		c.minute()
		a.e.Tick(nil, []Peer{{Fingerprint: pin(b), NodeID: b.id, Hostname: b.name}})
	}
	if len(a.notices) != 1 || !strings.Contains(a.notices[0], "3 checks in a row") {
		t.Fatalf("notices: %v", a.notices)
	}
}

// A server that was answering and then stops is announced after three checks
// also with the grace chosen: the grace covers only the start.
func TestGraceDoesNotDelayALaterOutage(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	a, b := newServer(c, 1, Settings{Peers: true, Grace: true}), newServer(c, 2, Settings{Peers: true, Grace: true})
	c.minute()
	a.e.Tick(nil, []Peer{{Fingerprint: pin(b), NodeID: b.id, Hostname: b.name, OK: true, Alerts: true}})
	for i := 1; i <= Misses; i++ {
		c.minute()
		a.e.Tick(nil, []Peer{{Fingerprint: pin(b), NodeID: b.id, Hostname: b.name}})
	}
	if len(a.notices) != 1 {
		t.Fatalf("notices: %v", a.notices)
	}
}

// The choice is saved only when on, and named in the activity words only then.
func TestGraceSettingIsLeftOutWhenOff(t *testing.T) {
	dir := testutil.TempDir(t)
	if err := Save(dir, Settings{Peers: true}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, File))
	if strings.Contains(string(raw), "grace") {
		t.Fatalf("off but saved: %s", raw)
	}
	if err := Save(dir, Settings{Peers: true, Grace: true}); err != nil {
		t.Fatal(err)
	}
	s, err := Load(dir)
	if err != nil || !s.Grace {
		t.Fatalf("load: %+v %v", s, err)
	}
	if !strings.HasSuffix(s.Words(), ", tasks off, grace on") || strings.Contains(Settings{}.Words(), "grace") {
		t.Fatalf("words: %q", s.Words())
	}
}
