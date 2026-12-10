package alerts

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }
func (c *clock) minute()        { c.t = c.t.Add(time.Minute) }

type server struct {
	e       *Engine
	id      string
	name    string
	notices []string
	record  []string
}

func newServer(c *clock, n int, s Settings) *server {
	sv := &server{e: New(), id: fmt.Sprintf("0000000%d-0000-4000-8000-000000000000", n), name: fmt.Sprintf("nas-%d", n)}
	sv.e.Now = c.now
	sv.e.Self = func() (string, string) { return sv.id, sv.name }
	sv.e.Notify = func(_, m string) error { sv.notices = append(sv.notices, m); return nil }
	sv.e.Audit = func(kind, actor, subject, detail string) {
		sv.record = append(sv.record, kind+":"+actor+":"+subject+":"+detail)
	}
	s, err := s.Normal()
	if err != nil {
		panic(err)
	}
	sv.e.Use(s, "")
	return sv
}

func pin(sv *server) string { return strings.Repeat(sv.id[7:8], 64) }

// cluster runs one round on every server that is up: each one checks every
// other one, exactly as the agent would.
func cluster(c *clock, servers []*server, down map[*server]bool) {
	c.minute()
	for _, sv := range servers {
		if down[sv] {
			continue
		}
		results := []Peer{}
		for _, other := range servers {
			if other != sv {
				results = append(results, Peer{Fingerprint: pin(other), NodeID: other.id, Hostname: other.name, OK: !down[other], Alerts: !down[other] && other.e.Sending()})
			}
		}
		sv.e.Tick(nil, results)
	}
}

func total(servers []*server) (n int, all []string) {
	for _, sv := range servers {
		n += len(sv.notices)
		all = append(all, sv.notices...)
	}
	return n, all
}

func TestNothingHappensWhileEverythingIsOff(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	sv := newServer(c, 1, Settings{})
	if sv.e.Settings().Any() || sv.e.Sending() {
		t.Fatal("something is on by default")
	}
	hot := Reading{PoolKnown: true, PoolPercent: 100, TempKnown: true, Temp: 105, MemoryKnown: true, Memory: 100, PoolMissing: true}
	for i := 0; i < 30; i++ {
		c.minute()
		sv.e.Tick(&hot, []Peer{{Fingerprint: strings.Repeat("9", 64), NodeID: "x", OK: false}})
	}
	if len(sv.notices) != 0 || len(sv.record) != 0 || len(sv.e.View().Active) != 0 {
		t.Fatalf("notices %v, record %v", sv.notices, sv.record)
	}
}

// Offline after three checks without an answer in a row, back after two with.
func TestOfflineAndBack(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	a, b := newServer(c, 1, Settings{Peers: true}), newServer(c, 2, Settings{Peers: true})
	servers, down := []*server{a, b}, map[*server]bool{}
	cluster(c, servers, down)
	cluster(c, servers, down)
	if n, all := total(servers); n != 0 {
		t.Fatalf("notices while all is well: %v", all)
	}
	// One and two misses, then an answer: no notice, and the count starts again.
	down[b] = true
	cluster(c, servers, down)
	cluster(c, servers, down)
	down[b] = false
	cluster(c, servers, down)
	down[b] = true
	cluster(c, servers, down)
	cluster(c, servers, down)
	if len(a.notices) != 0 {
		t.Fatalf("notice before three misses in a row: %v", a.notices)
	}
	cluster(c, servers, down)
	if len(a.notices) != 1 || !strings.Contains(a.notices[0], "nas-2 is not answering") || !strings.Contains(a.notices[0], "nas-1") {
		t.Fatalf("offline notice: %v", a.notices)
	}
	if got := a.e.View().Active; len(got) != 1 || got[0].Key != "offline" || got[0].Subject != "nas-2" {
		t.Fatalf("active: %+v", got)
	}
	for i := 0; i < 90; i++ {
		cluster(c, servers, down)
	}
	if len(a.notices) != 1 {
		t.Fatalf("the notice was repeated: %v", a.notices)
	}
	// One answer is not yet "back".
	down[b] = false
	cluster(c, servers, down)
	if len(a.notices) != 1 {
		t.Fatal("back after one answer")
	}
	cluster(c, servers, down)
	if len(a.notices) != 2 || !strings.Contains(a.notices[1], "nas-2 is answering again") || len(a.e.View().Active) != 0 {
		t.Fatalf("back notice: %v", a.notices)
	}
	want := []string{audit.AlertRaised + ":server:" + pin(b) + ":server offline", audit.AlertCleared + ":server:" + pin(b) + ":server offline"}
	if strings.Join(a.record, " ") != strings.Join(want, " ") {
		t.Fatalf("record: %v", a.record)
	}
	// The server that was away says nothing about itself or the others.
	if len(b.notices) != 0 || len(b.record) != 0 {
		t.Fatalf("the returning server sent %v", b.notices)
	}
}

// A server that flaps does not produce a notice every few minutes.
func TestFlappingServerIsNotAStream(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	a, b := newServer(c, 1, Settings{Peers: true}), newServer(c, 2, Settings{Peers: true})
	servers, down := []*server{a, b}, map[*server]bool{}
	cluster(c, servers, down)
	for cycle := 0; cycle < 6; cycle++ { // 6 × 6 minutes
		down[b] = true
		for i := 0; i < 4; i++ {
			cluster(c, servers, down)
		}
		down[b] = false
		for i := 0; i < 2; i++ {
			cluster(c, servers, down)
		}
	}
	if len(a.notices) != 2 { // one "not answering", one "answering again"
		t.Fatalf("%d notices in 36 minutes of flapping: %v", len(a.notices), a.notices)
	}
	if len(a.record) != 12 {
		t.Fatalf("the record must keep every change: %d entries", len(a.record))
	}
}

// With three to five servers that all watch, one server going down gives
// exactly one notice and one recovery notice, from the lowest node ID left.
func TestOneNoticePerEvent(t *testing.T) {
	for n := 3; n <= 5; n++ {
		for victim := 0; victim < n; victim++ {
			c := &clock{t: time.Unix(1_800_000_000, 0)}
			var servers []*server
			for i := 0; i < n; i++ {
				servers = append(servers, newServer(c, i+1, Settings{Peers: true}))
			}
			down := map[*server]bool{}
			cluster(c, servers, down)
			down[servers[victim]] = true
			for i := 0; i < 12; i++ {
				cluster(c, servers, down)
			}
			sender := servers[0]
			if victim == 0 {
				sender = servers[1]
			}
			count, all := total(servers)
			if count != 1 || len(sender.notices) != 1 || !strings.Contains(all[0], servers[victim].name+" is not answering") {
				t.Fatalf("%d servers, %s down: %d notices %v (sender %s has %d)", n, servers[victim].name, count, all, sender.name, len(sender.notices))
			}
			down[servers[victim]] = false
			for i := 0; i < 12; i++ {
				cluster(c, servers, down)
			}
			count, all = total(servers)
			if count != 2 || len(sender.notices) != 2 || !strings.Contains(all[len(all)-1], "answering again") {
				t.Fatalf("%d servers, %s back: %d notices %v", n, servers[victim].name, count, all)
			}
		}
	}
}

// The usual sender and another server go down together: the next server in
// line announces both, once.
func TestNextServerTakesOverWhenTheSenderIsGoneToo(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	var servers []*server
	for i := 0; i < 4; i++ {
		servers = append(servers, newServer(c, i+1, Settings{Peers: true}))
	}
	down := map[*server]bool{}
	cluster(c, servers, down)
	// nas-3 dies first; nas-1 (the sender) dies one minute later, before it
	// could have announced it.
	down[servers[2]] = true
	cluster(c, servers, down)
	down[servers[0]] = true
	for i := 0; i < 15; i++ {
		cluster(c, servers, down)
	}
	if len(servers[1].notices) != 2 || len(servers[3].notices) != 0 {
		t.Fatalf("nas-2 sent %v, nas-4 sent %v", servers[1].notices, servers[3].notices)
	}
	got := strings.Join(servers[1].notices, " | ")
	if !strings.Contains(got, "nas-3 is not answering") || !strings.Contains(got, "nas-1 is not answering") {
		t.Fatalf("notices: %s", got)
	}
}

// Only servers that send count for the tie-break; the administrator can
// force or silence a server.
func TestSenderChoice(t *testing.T) {
	run := func(settings ...Settings) []*server {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		var servers []*server
		for i, s := range settings {
			servers = append(servers, newServer(c, i+1, s))
		}
		down := map[*server]bool{}
		cluster(c, servers, down)
		down[servers[len(servers)-1]] = true
		for i := 0; i < 10; i++ {
			cluster(c, servers, down)
		}
		return servers
	}
	on, off := Settings{Peers: true}, Settings{}
	// The lowest server has notices off: the next one sends.
	s := run(off, on, on, on)
	if len(s[0].notices) != 0 || len(s[1].notices) != 1 || len(s[2].notices) != 0 {
		t.Fatalf("lowest off: %v %v %v", s[0].notices, s[1].notices, s[2].notices)
	}
	// "Never this server" on the lowest: the same.
	s = run(Settings{Peers: true, Send: SendNever}, on, on, on)
	if len(s[0].notices) != 0 || len(s[1].notices) != 1 || s[0].e.Sending() {
		t.Fatalf("lowest never: %v %v", s[0].notices, s[1].notices)
	}
	// "Always this server" sends in addition to the automatic sender.
	s = run(on, on, Settings{Peers: true, Send: SendAlways}, on)
	if len(s[0].notices) != 1 || len(s[1].notices) != 0 || len(s[2].notices) != 1 {
		t.Fatalf("always: %v %v %v", s[0].notices, s[1].notices, s[2].notices)
	}
	// A view says whether this server is the sender right now.
	if !s[0].e.View().Sender || s[1].e.View().Sender || s[0].e.View().Watching != 3 {
		t.Fatalf("view: %+v %+v", s[0].e.View(), s[1].e.View())
	}
}

// A server that never answered since the agent started is announced too; a
// link that is removed is forgotten without a notice.
func TestNeverSeenAndRemovedServers(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	a := newServer(c, 1, Settings{Peers: true})
	gone := Peer{Fingerprint: strings.Repeat("7", 64), NodeID: "00000007-0000-4000-8000-000000000000", Hostname: "nas-7"}
	for i := 0; i < 3; i++ {
		c.minute()
		a.e.Tick(nil, []Peer{gone})
	}
	if len(a.notices) != 1 {
		t.Fatalf("notices: %v", a.notices)
	}
	c.minute()
	a.e.Tick(nil, []Peer{})
	if len(a.notices) != 1 || len(a.e.View().Active) != 0 || a.e.View().Watching != 0 {
		t.Fatalf("after removal: %v %+v", a.notices, a.e.View())
	}
	// Switching the notices off forgets what was seen.
	a.e.Use(Settings{Version: 1, Send: SendAuto}, "")
	if a.e.View().Watching != 0 || a.e.Sending() {
		t.Fatal("state kept after switching off")
	}
}

// A limit must stay crossed for its whole window; one good reading starts
// the window again; two good readings in a row end a raised alert.
func TestLimitsWindowsAndRecovery(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	a := newServer(c, 1, Settings{PoolPercent: 90, CPUTemp: 80, MemoryPercent: 95, PoolMissing: true})
	fine := Reading{PoolName: "tank", PoolKnown: true, PoolPercent: 50, TempKnown: true, Temp: 45, MemoryKnown: true, Memory: 40}
	tick := func(r Reading) { c.minute(); a.e.Tick(&r, nil) }
	tick(fine)
	full := fine
	full.PoolPercent = 92.4
	for i := 0; i < 4; i++ {
		tick(full)
	}
	tick(fine) // the window starts again
	for i := 0; i < 5; i++ {
		tick(full)
	}
	if len(a.notices) != 0 {
		t.Fatalf("notice before five minutes in a row: %v", a.notices)
	}
	tick(full)
	if len(a.notices) != 1 || a.notices[0] != "tank on nas-1 is 92 % full (limit 90 %)." {
		t.Fatalf("pool notice: %v", a.notices)
	}
	for i := 0; i < 200; i++ {
		tick(full)
	}
	if len(a.notices) != 1 {
		t.Fatalf("repeated: %d", len(a.notices))
	}
	tick(fine)
	if len(a.notices) != 1 || len(a.e.View().Active) != 1 {
		t.Fatal("ended after one good reading")
	}
	tick(fine)
	if len(a.notices) != 2 || a.notices[1] != "tank on nas-1 is below 90 % again." || len(a.e.View().Active) != 0 {
		t.Fatalf("recovery: %v", a.notices)
	}
	if got := strings.Join(a.record, " "); got != "alert-raised:server:pool-space:pool space alert-cleared:server:pool-space:pool space" {
		t.Fatalf("record: %s", got)
	}

	// Temperature for 5 minutes, memory for 10, a missing pool for 2.
	a.notices = nil
	hot := fine
	hot.Temp, hot.Memory, hot.PoolMissing = 83, 97, true
	var at []int
	for i := 1; i <= 12; i++ {
		tick(hot)
		for len(at) < len(a.notices) {
			at = append(at, i)
		}
	}
	if len(a.notices) != 3 || at[0] != 3 || at[1] != 6 || at[2] != 11 ||
		!strings.Contains(a.notices[0], "selected pool of nas-1 is not mounted") || !strings.Contains(a.notices[1], "83 °C") || !strings.Contains(a.notices[2], "97 %") {
		t.Fatalf("notices %v at rounds %v", a.notices, at)
	}
	if len(a.e.View().Active) != 3 {
		t.Fatalf("active: %+v", a.e.View().Active)
	}
	// No sensor reading is neither a new alert nor the end of one.
	blind := fine
	blind.TempKnown = false
	tick(blind)
	tick(blind)
	keys := ""
	for _, x := range a.e.View().Active {
		keys += x.Key + " "
	}
	if keys != "cpu-temperature " {
		t.Fatalf("active with no sensor reading: %q", keys)
	}
}

// After an alert ended, the same thing going wrong again within the hour is
// recorded but not sent a second time.
func TestCooldown(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	a := newServer(c, 1, Settings{PoolMissing: true})
	tick := func(missing bool) { c.minute(); a.e.Tick(&Reading{PoolMissing: missing}, nil) }
	episode := func() {
		for i := 0; i < 3; i++ {
			tick(true)
		}
		tick(false)
		tick(false)
	}
	episode()
	if len(a.notices) != 2 {
		t.Fatalf("first episode: %v", a.notices)
	}
	episode()
	episode()
	if len(a.notices) != 2 || len(a.record) != 6 {
		t.Fatalf("within the hour: %d notices, %d entries", len(a.notices), len(a.record))
	}
	for i := 0; i < 60; i++ {
		tick(false)
	}
	episode()
	if len(a.notices) != 4 {
		t.Fatalf("after the hour: %d notices", len(a.notices))
	}
}

func TestSettingsFile(t *testing.T) {
	dir := testutil.TempDir(t)
	s, err := Load(dir)
	if err != nil || s.Any() || s.Send != SendAuto {
		t.Fatalf("no file: %+v %v", s, err)
	}
	want := Settings{Peers: true, Send: SendNever, PoolPercent: 90, CPUTemp: 85, MemoryPercent: 95, PoolMissing: true}
	if err := Save(dir, want); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, File))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", st, err)
	}
	want.Version = 1
	if got, err := Load(dir); err != nil || got != want {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	for name, bad := range map[string]Settings{
		"pool 10":   {PoolPercent: 10},
		"pool 100":  {PoolPercent: 100},
		"temp 20":   {CPUTemp: 20},
		"temp 500":  {CPUTemp: 500},
		"memory -1": {MemoryPercent: -1},
		"send":      {Send: "everyone"},
	} {
		if err := Save(dir, bad); err == nil {
			t.Errorf("saved: %s", name)
		}
	}
	if got, _ := Load(dir); got != want {
		t.Fatal("a refused save changed the file")
	}
	// A damaged or oversized file leaves everything off and says so.
	for _, content := range []string{"{not json", `{"send":"everyone"}`, `{"pool_percent":3}`, strings.Repeat(" ", 5000) + "{}"} {
		if err := os.WriteFile(filepath.Join(dir, File), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := Load(dir); err == nil || got.Any() {
			t.Errorf("%.20q: %+v %v", content, got, err)
		}
	}
}

func TestTestNotification(t *testing.T) {
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	a := newServer(c, 1, Settings{})
	if err := a.e.Test(); err != nil || len(a.notices) != 1 || !strings.Contains(a.notices[0], "Test notification from nas-1") {
		t.Fatalf("test: %v %v", err, a.notices)
	}
	if strings.Join(a.record, "") != "alert-raised:administrator:test:test notification" {
		t.Fatalf("record: %v", a.record)
	}
	a.e.Notify = func(string, string) error { return errors.New("no socket") }
	if err := a.e.Test(); err == nil || len(a.record) != 1 {
		t.Fatal("a failed test was reported or recorded as sent")
	}
}
