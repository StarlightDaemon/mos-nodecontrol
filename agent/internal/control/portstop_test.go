package control

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// publishPort makes the operator's project "app" on n publish 127.0.0.1:18099.
func publishPort(t *testing.T, n composeNode) {
	t.Helper()
	file := filepath.Join(filepath.Dir(n.mos.stackFile("app")), "model.json")
	raw, err := os.ReadFile(file)
	must(t, err)
	var model map[string]any
	must(t, json.Unmarshal(raw, &model))
	web := model["services"].(map[string]any)["web"].(map[string]any)
	web["ports"] = []map[string]any{{"mode": "ingress", "target": 80, "published": "18099", "protocol": "tcp", "host_ip": "127.0.0.1"}}
	raw, err = json.Marshal(model)
	must(t, err)
	must(t, os.WriteFile(file, raw, 0o600))
}

// listens sets the listening TCP sockets n's plan and move check read, as
// lines of /proc/net/tcp (the address as the kernel prints it, port 46B3 is 18099).
func listens(t *testing.T, n composeNode, local ...string) {
	t.Helper()
	text := "  sl  local_address rem_address   st\n"
	for i, l := range local {
		text += "   " + string(rune('0'+i)) + ": " + l + " 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1 1 0 100 0 0 10 0\n"
	}
	testutil.WriteFile(t, filepath.Join(n.s.plan.proc, "net", "tcp"), text)
}

// A published port that another program certainly holds on the destination
// stops the move: in the plan, and in the destination's own check when the
// move is asked for all the same. Nothing is stopped on the source (D-091).
func TestAPublishedPortHeldOnTheDestinationStopsTheMove(t *testing.T) {
	a, b, _ := composeHosts(t)
	operatorProject(t, a, "")
	publishPort(t, a)
	plan := func() MovePlan {
		p, err := a.s.makePlan(context.Background(), Command{Node: a.id.NodeID, Operation: "plan", Kind: "compose", Name: "app", Destination: b.id.NodeID})
		must(t, err)
		return p
	}
	const check = "The ports the project publishes are free on the destination"

	// The port is free: the plan is ready and says nothing about ports.
	if p := plan(); !p.Ready || len(p.Ties) != 0 || checkFailed(p, check) {
		t.Fatalf("free port: ready %v, ties %+v, checks %+v", p.Ready, p.Ties, p.Checks)
	}
	// Another address holds the same port number: no collision is certain,
	// so the plan stays ready and keeps its note.
	listens(t, b, "0900000A:46B3")
	if p := plan(); !p.Ready || len(p.Ties) != 1 || p.Ties[0].Refused || !strings.Contains(p.Ties[0].What, "published port tcp/18099, already in use on the destination") || checkFailed(p, check) {
		t.Fatalf("the port number on another address: ready %v, ties %+v, checks %+v", p.Ready, p.Ties, p.Checks)
	}
	// A listener on all addresses holds it: a failed check, and no second line for the same port.
	listens(t, b, "00000000:0016", "00000000:46B3")
	p := plan()
	if p.Ready || len(p.Ties) != 0 || !checkFailed(p, check) {
		t.Fatalf("held port: ready %v, ties %+v, checks %+v", p.Ready, p.Ties, p.Checks)
	}
	for _, c := range p.Checks {
		if c.What == check && c.Detail != "tcp/18099 is in use there; free the port on the destination, or change the project's port" {
			t.Fatalf("detail: %q", c.Detail)
		}
	}

	// The move asked for all the same is refused by the destination before
	// anything is stopped. The plan is made while the port is free, as an
	// operator's page would hold an older plan.
	listens(t, b)
	free := plan()
	if !free.Ready {
		t.Fatalf("plan before the move: %+v %+v", free.Ties, free.Checks)
	}
	listens(t, b, "0100007F:46B3")
	q := Command{Node: a.id.NodeID, Operation: "auto-move", Kind: "compose", Name: "app", Destination: b.id.NodeID,
		Memory: *free.MemoryMiB, Archive: *free.ArchiveMiB, Expanded: *free.ExpandedMiB}
	err := a.s.autoMove(context.Background(), q, "11111111-1111-4111-8111-111111111111", func(int, string) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "placement refused: published port in use on the destination: tcp/18099") {
		t.Fatalf("move onto a held port: %v", err)
	}
	if !a.mos.running["app"] || b.mos.running["app"] {
		t.Fatalf("after the refusal: running on the source %v, on the destination %v", a.mos.running["app"], b.mos.running["app"])
	}
	// With the port free again the same move goes through. A port taken
	// after the source is fenced (here: while the source writes its archive)
	// does not stop the move at the destination's preparation: the project
	// is stopped by then, and the start itself reports a port that is still
	// held (D-090).
	listens(t, b)
	helper, late := a.s.native, false
	a.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		if op == "export" {
			late = true
			listens(t, b, "00000000:46B3")
		}
		return helper(r, op, g, out)
	}
	if _, err := automaticCompose(t, a, b, ""); err != nil {
		t.Fatalf("move with the port free until the fence: %v", err)
	}
	if !late {
		t.Fatal("the move never wrote its archive")
	}
	if a.mos.running["app"] || !b.mos.running["app"] {
		t.Fatalf("after the move: running on the source %v, on the destination %v", a.mos.running["app"], b.mos.running["app"])
	}
}

func TestThePlanNamesTheHeldPorts(t *testing.T) {
	many := []string{}
	for i := range 17 {
		many = append(many, "tcp/"+strconv.Itoa(8000+i))
	}
	for list, want := range map[string]string{
		"tcp/80":                      "tcp/80 is",
		"tcp/80, tcp/443":             "tcp/80, tcp/443 are",
		"tcp/80, <b>, tcp/999999":     "tcp/80 is",
		"something else":              "a published port is",
		strings.Join(many, ", "):      strings.Join(many[:16], ", ") + " and more are",
		strings.Join(many[:16], ", "): strings.Join(many[:16], ", ") + " are",
	} {
		if got := cleanPorts(list); got != want {
			t.Errorf("%q: got %q, want %q", list, got, want)
		}
	}
}

func TestListeningV4AndPublishedOf(t *testing.T) {
	dir := testutil.TempDir(t)
	must(t, os.MkdirAll(filepath.Join(dir, "net"), 0o700))
	testutil.WriteFile(t, filepath.Join(dir, "net", "tcp"), "  sl  local_address rem_address   st\n"+
		"   0: 0100007F:46B3 00000000:0000 0A 0\n"+ // 127.0.0.1:18099, listening
		"   1: 00000000:0016 00000000:0000 0A 0\n"+ // all addresses, port 22
		"   2: 0500000A:01BB 0900000A:C350 01 0\n"+ // an established connection, not a listener
		"   3: 0100007F:ZZZZ 00000000:0000 0A 0\n"+ // not a port
		"   4: 00000000000000000000000001000000:0050 00000000000000000000000000000000:0000 0A 0\n"+ // not an IPv4 line
		"short\n")
	if got := strings.Join(listeningV4(dir), " "); got != "tcp/127.0.0.1/18099 tcp/0.0.0.0/22" {
		t.Fatalf("listening: %q", got)
	}
	if got := listeningV4(filepath.Join(dir, "missing")); len(got) != 0 {
		t.Fatalf("without the file: %v", got)
	}
	spec := `{"services":{"b":{"ports":[{"published":"8080","protocol":"udp","host_ip":"127.0.0.1"},{"published":443}]},"a":{"ports":[{"published":"80","target":80}]}}}`
	if got := strings.Join(publishedOf([]byte(spec)), " "); got != "tcp//443 tcp//80 udp/127.0.0.1/8080" {
		t.Fatalf("published: %q", got)
	}
	// Entry by entry, as the helper reads them (tests/fences_test.py has the
	// same list): an entry of another form is left out and takes no other with it.
	spec = `{"services":{"web":{"ports":[{"published":"8000-8010"},{"published":"80","protocol":"sctp"},{"published":"80","host_ip":"host name"},
		{"published":"80","host_ip":7},{"published":""},{"target":80},"80:80",null,{"published":8443}]},"other":"text","more":{"ports":"80"},
		"null":{"ports":[{"published":"81","host_ip":null},{"published":"82","protocol":null},{"published":8443},{"published":4.43e2}]}}}`
	if got := strings.Join(publishedOf([]byte(spec)), " "); got != "tcp//8443" {
		t.Fatalf("published, other forms: %q", got)
	}
	for _, bad := range []string{"", "not json", `{"services":[]}`} {
		if got := publishedOf([]byte(bad)); len(got) != 0 {
			t.Fatalf("published of %q: %v", bad, got)
		}
	}
}
