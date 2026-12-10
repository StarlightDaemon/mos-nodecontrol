package control

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/storage"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// The cluster terminal (OL-056, D-074): named read-only commands only, off
// by default on the receiver, signed, one a second from each sender, plain
// bounded text, recorded on both sides.
func TestTerminalRunsOnlyNamedReadOnlyCommands(t *testing.T) {
	a, b, c := newPeer(t, 1), newPeer(t, 2), newPeer(t, 3)
	link(t, a, b)
	link(t, a, c)
	routeAll(a, b, c)
	routeAll(b, a)
	routeAll(c, a)
	deskA, recordA := adminDesk(t, a)
	deskB, recordB := adminDesk(t, b)
	proc := testutil.TempDir(t)
	testutil.WriteFile(t, filepath.Join(proc, "uptime"), "93784.5 1000.0\n")
	b.s.plan = &planHooks{proc: proc}
	temp := 41
	b.s.Storage = func() storage.Answer {
		return storage.Answer{SMART: "smartd", Disks: []storage.Disk{{Name: "sda", Model: "Disk\x1b[31m One", TempC: &temp}}}
	}
	b.s.Activity = func(limit int) []audit.Entry {
		return []audit.Entry{{Time: "2026-12-08T10:00:00Z", Kind: "peer-paired", Actor: "administrator", Detail: "x"}}
	}
	run := func(command string, nodes ...string) []TerminalResult {
		t.Helper()
		for _, n := range []testPeer{b, c} { // one command a second from each sender
			n.s.terminal.mu.Lock()
			n.s.terminal.last = nil
			n.s.terminal.mu.Unlock()
		}
		r := deskA(desktopRequest{Action: "terminal", Terminal: command, Nodes: nodes})
		if r.Code != 200 {
			t.Fatalf("%s: %d %s", command, r.Code, r.Body)
		}
		var out []TerminalResult
		must(t, json.Unmarshal(r.Body.Bytes(), &out))
		return out
	}
	// Off by default everywhere.
	got := run("status")
	if len(got) != 2 || !strings.Contains(got[0].Error, "off on this server") || !strings.Contains(got[1].Error, "off on this server") {
		t.Fatalf("off by default: %+v", got)
	}
	if r := deskB(desktopRequest{Action: "terminal-allow", On: true}); r.Code != 200 {
		t.Fatalf("allow: %d %s", r.Code, r.Body)
	}
	want := map[string]string{"status": "MOS NodeControl", "uptime": "up 1d 2h 3m", "disks": "sda Disk[31m One · 41 °C", "log": "2026-12-08T10:00:00Z peer-paired administrator x", "tasks": "task"}
	for command, text := range want {
		got = run(command, b.id.NodeID)
		if len(got) != 1 || got[0].Error != "" || !strings.Contains(got[0].Output, text) {
			t.Fatalf("%s: %+v", command, got)
		}
		if strings.ContainsRune(got[0].Output, 0x1b) {
			t.Fatalf("%s: a control character reached the output", command)
		}
	}
	// One server answers, the other refuses; each under its name.
	got = run("versions")
	if got[0].Node == got[1].Node || (got[0].Error == "") == (got[1].Error == "") {
		t.Fatalf("all: %+v", got)
	}
	// Only listed commands, only linked servers.
	for _, bad := range []desktopRequest{{Action: "terminal", Terminal: "rm -rf /"}, {Action: "terminal", Terminal: "status", Nodes: []string{"not-linked"}}} {
		if r := deskA(bad); r.Code == 200 {
			t.Fatalf("accepted %q", bad.Terminal)
		}
	}
	var raw terminalAnswer
	if err := a.s.rpc(t.Context(), b.id.NodeID, "terminal", map[string]string{"command": "sh -c id"}, &raw); err == nil {
		t.Fatal("a free-form command was accepted")
	}
	// One a second from each sender.
	b.s.terminal.mu.Lock()
	b.s.terminal.last = nil
	b.s.terminal.mu.Unlock()
	must(t, a.s.rpc(t.Context(), b.id.NodeID, "terminal", terminalRequest{Command: "versions"}, &raw))
	// As if the first command came just now, however long it took here.
	b.s.terminal.mu.Lock()
	b.s.terminal.last[a.id.NodeID] = time.Now().Add(time.Minute)
	b.s.terminal.mu.Unlock()
	if err := a.s.rpc(t.Context(), b.id.NodeID, "terminal", terminalRequest{Command: "versions"}, &raw); err == nil || !strings.Contains(err.Error(), "one command a second") {
		t.Fatalf("second within a second: %v", err)
	}
	// Bounded, plain text.
	if p := printable(strings.Repeat("é", maxOutput)); len(p) > maxOutput || !strings.HasSuffix(p, "(cut)") {
		t.Fatalf("bound: %d", len(p))
	}
	ra, rb := strings.Join(recorded(recordA), "\n"), strings.Join(recorded(recordB), "\n")
	if !strings.Contains(ra, "terminal-sent:administrator:"+b.id.NodeID+":uptime answered") || !strings.Contains(ra, "terminal-sent:administrator:"+c.id.NodeID+":status not answered") {
		t.Fatalf("record a: %s", ra)
	}
	if !strings.Contains(rb, "terminal-allowed:administrator::read-only commands from linked servers on") || !strings.Contains(rb, "terminal-received:peer:"+a.id.NodeID+":disks") {
		t.Fatalf("record b: %s", rb)
	}
}
