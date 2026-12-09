package alerts

import (
	"strings"
	"testing"
	"time"
)

// A notice that an alert started goes out with MOS's "warning" priority,
// the notice that it ended with the normal one (HARDENING H5, platform
// review B5).
func TestStartedAlertsAreWarnings(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	a, b := newServer(c, 1, Settings{Peers: true}), newServer(c, 2, Settings{Peers: true})
	var warnings []string
	a.e.NotifyWarning = func(_, m string) error { warnings = append(warnings, m); return nil }
	servers, down := []*server{a, b}, map[*server]bool{b: true}
	for i := 0; i < 4; i++ {
		cluster(c, servers, down)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "nas-2 is not answering") || len(a.notices) != 0 {
		t.Fatalf("warnings %v, normal %v", warnings, a.notices)
	}
	down[b] = false
	for i := 0; i < 4; i++ {
		cluster(c, servers, down)
	}
	if len(warnings) != 1 || len(a.notices) != 1 || !strings.Contains(a.notices[0], "nas-2 is answering again") {
		t.Fatalf("warnings %v, normal %v", warnings, a.notices)
	}
}
