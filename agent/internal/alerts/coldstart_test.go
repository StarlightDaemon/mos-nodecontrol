package alerts

import (
	"strings"
	"testing"
	"time"
)

// coldStart starts watching (agent start, or the notice just turned on) with
// b not answering from the first check, and runs minutes rounds on a only. b
// answers from round answersAt on (0: never).
func coldStart(t *testing.T, minutes int, answersAt int) *server {
	t.Helper()
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	a, b := newServer(c, 1, Settings{Peers: true}), newServer(c, 2, Settings{Peers: true})
	for i := 1; i <= minutes; i++ {
		up := answersAt > 0 && i >= answersAt
		c.minute()
		a.e.Tick(nil, []Peer{{Fingerprint: pin(b), NodeID: b.id, Hostname: b.name, OK: up, Alerts: up}})
	}
	return a
}

// A paired server that is already down when watching begins (for example
// after a power cut that took two servers down and brought one back) is
// announced once, after Misses checks like any other.
func TestColdStartPeerReallyDown(t *testing.T) {
	if a := coldStart(t, Misses-1, 0); len(a.notices) != 0 {
		t.Fatalf("notice before %d checks: %v", Misses, a.notices)
	}
	a := coldStart(t, 90, 0)
	if len(a.notices) != 1 || !strings.Contains(a.notices[0], "nas-2 is not answering") {
		t.Fatalf("notices: %v", a.notices)
	}
}

// A paired server that answers within the first Misses-1 checks raises
// nothing. One that needs longer (the network was still coming up) gives an
// "offline" and an "answering again" notice: the price of announcing a
// server that is really down at start.
func TestColdStartPeerAnswersLate(t *testing.T) {
	if a := coldStart(t, 30, Misses); len(a.notices) != 0 || len(a.record) != 0 {
		t.Fatalf("notice for a server that answered on check %d: %v", Misses, a.notices)
	}
	a := coldStart(t, 30, Misses+1)
	if len(a.notices) != 2 || !strings.Contains(a.notices[1], "answering again") {
		t.Fatalf("notices: %v", a.notices)
	}
}
