package control

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
)

// Deploying one Compose project to several servers (F-12, D-073): off on
// each receiver until its administrator turns it on, signed, once per
// request ID, refused for a name in use, created through MOS's own Compose
// API, stopped unless a start was asked for, recorded on both sides.

type composeMOS struct {
	mu    sync.Mutex
	calls []string
}

func (f *composeMOS) seen() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

func composeHost(t *testing.T, n testPeer) *composeMOS {
	f := &composeMOS{}
	rt := browserMOS(func(r *http.Request) (*http.Response, error) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		f.mu.Lock()
		if r.Method != "GET" {
			f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
		}
		f.mu.Unlock()
		answer := "[]"
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/docker/mos/compose/stacks":
			answer = `[{"name":"taken","running":true}]`
		case r.URL.Path == "/api/v1/docker/mos/compose/templates":
			answer = `{"installed":["template-name"],"removed":[]}`
		case r.Method == "POST":
			answer = `{}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(answer))}, nil
	})
	n.s.Write = inventory.WithTransport("http://127.0.0.1/api/v1", rt)
	must(t, n.s.Write.Unlock("fixture"))
	n.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", rt)
	must(t, n.s.Federation.Inventory.Unlock("fixture"))
	return f
}

const testYAML = "services:\n  web:\n    image: example/web:1\n"

func TestDeployIsOffSignedOnceAndRecordedOnBothSides(t *testing.T) {
	a, b, c := newPeer(t, 1), newPeer(t, 2), newPeer(t, 3)
	link(t, a, b)
	link(t, a, c)
	routeAll(a, b, c)
	routeAll(b, a)
	routeAll(c, a)
	deskA, recordA := adminDesk(t, a)
	deskB, recordB := adminDesk(t, b)
	mosB, mosC := composeHost(t, b), composeHost(t, c)
	send := func(name string, start bool, nodes ...string) DeployView {
		t.Helper()
		r := deskA(desktopRequest{Action: "deploy-send", Deploy: &DeploySend{Nodes: nodes, Name: name, YAML: testYAML, Start: start}})
		if r.Code != 200 {
			t.Fatalf("deploy-send: %d %s", r.Code, r.Body)
		}
		deadline := time.Now().Add(10 * time.Second)
		for a.s.deployView().Running {
			if time.Now().After(deadline) {
				t.Fatal("the deploy did not finish")
			}
			time.Sleep(5 * time.Millisecond)
		}
		return a.s.deployView()
	}
	// Off by default on the receiver: nothing reaches MOS.
	v := send("web", false, b.id.NodeID)
	if len(v.Results) != 1 || v.Results[0].Created || !strings.Contains(v.Results[0].Message, "is off on this server") {
		t.Fatalf("off by default: %+v", v)
	}
	if mosB.seen() != "" {
		t.Fatalf("MOS was called: %s", mosB.seen())
	}
	// Turned on by b's administrator (recorded), c stays off.
	if r := deskB(desktopRequest{Action: "deploy-allow", On: true}); r.Code != 200 {
		t.Fatalf("deploy-allow: %d %s", r.Code, r.Body)
	}
	if info, err := os.Stat(filepath.Join(b.s.Config.StateDir, DeployFile)); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("settings file: %v %v", info, err)
	}
	// Created stopped on b, refused on c.
	v = send("web", false, b.id.NodeID, c.id.NodeID)
	if len(v.Results) != 2 || !v.Results[0].Created || v.Results[0].Started || v.Results[1].Created {
		t.Fatalf("deploy: %+v", v)
	}
	got := mosB.seen()
	if !strings.Contains(got, `POST /api/v1/docker/mos/compose/stacks {"name":"web","no_autoupdate":true,"yaml":"services:\n  web:\n    image: example/web:1\n"}`) || !strings.Contains(got, "POST /api/v1/docker/mos/compose/stacks/web/stop") {
		t.Fatalf("MOS calls on b: %s", got)
	}
	if mosC.seen() != "" {
		t.Fatalf("MOS called on c: %s", mosC.seen())
	}
	// Started when asked: no stop.
	before := strings.Count(mosB.seen(), "/stop")
	v = send("web2", true, b.id.NodeID)
	if !v.Results[0].Started || strings.Count(mosB.seen(), "/stop") != before {
		t.Fatalf("start: %+v %s", v, mosB.seen())
	}
	// Names in use are refused: a MOS project, a MOS template.
	for name, why := range map[string]string{"taken": "Compose project named taken exists", "template-name": "MOS template named template-name exists"} {
		if v = send(name, false, b.id.NodeID); v.Results[0].Created || !strings.Contains(v.Results[0].Message, why) {
			t.Fatalf("%s: %+v", name, v)
		}
	}
	// One request ID runs once.
	q := DeployRequest{RequestID: "0f0f0f0f-0000-4000-8000-000000000001", Name: "web3", YAML: testYAML}
	var first, second DeployAnswer
	must(t, a.s.rpc(t.Context(), b.id.NodeID, "deploy", q, &first))
	must(t, a.s.rpc(t.Context(), b.id.NodeID, "deploy", q, &second))
	if !first.Created || !strings.HasPrefix(second.Message, "already handled: ") || strings.Count(mosB.seen(), `"name":"web3"`) != 1 {
		t.Fatalf("twice: %+v %+v", first, second)
	}
	// Bad requests: a linked server only, a sane name and definition.
	for _, bad := range []DeploySend{{Nodes: []string{"not-linked"}, Name: "x", YAML: testYAML}, {Nodes: []string{b.id.NodeID}, Name: "../x", YAML: testYAML}, {Nodes: []string{b.id.NodeID}, Name: "x", YAML: strings.Repeat("a", 16<<10+1)}, {Nodes: []string{b.id.NodeID}, Name: "x", YAML: ""}} {
		if r := deskA(desktopRequest{Action: "deploy-send", Deploy: &bad}); r.Code == 200 {
			t.Fatalf("accepted %+v", bad.Nodes)
		}
	}
	// Recorded on both sides, without the definition.
	ra, rb := strings.Join(recorded(recordA), "\n"), strings.Join(recorded(recordB), "\n")
	if !strings.Contains(ra, "deploy-sent:administrator:"+b.id.NodeID+":web created") || !strings.Contains(ra, "deploy-sent:administrator:"+c.id.NodeID+":web refused") {
		t.Fatalf("record a: %s", ra)
	}
	if !strings.Contains(rb, "deploy-allowed:administrator::deploys from linked servers on") || !strings.Contains(rb, "deploy-received:peer:"+a.id.NodeID+":web created, stopped") || !strings.Contains(rb, "web2 created, started") {
		t.Fatalf("record b: %s", rb)
	}
	if strings.Contains(ra+rb, "example/web") {
		t.Fatal("the definition reached the record")
	}
}
