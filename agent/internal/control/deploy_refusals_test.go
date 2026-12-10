package control

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

// deployTo sends one deploy request from a to b and returns b's answer.
func deployTo(t *testing.T, a, b testPeer, name, yaml string) DeployAnswer {
	t.Helper()
	var got DeployAnswer
	must(t, a.s.rpc(t.Context(), b.id.NodeID, "deploy", DeployRequest{RequestID: uuid.NewString(), Name: name, YAML: yaml}, &got))
	return got
}

// A deploy cannot reach another project: names are lower case, an existing
// project is found whatever its case, a top-level name: is refused, and a
// name with a move record is refused. Refusals that need nothing from MOS
// are not recorded per request, so a linked server cannot fill the activity
// record (candidate review C-03, M-06, M-12).
func TestDeployRefusesWhatCouldReachAnotherProject(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	link(t, a, b)
	routeAll(a, b)
	routeAll(b, a)
	_, recordB := adminDesk(t, b)
	mosB := composeHost(t, b)
	// MOS on b has the stack "Web" (capital W): Compose names it compose_web.
	stacks := browserMOS(func(r *http.Request) (*http.Response, error) {
		answer := "[]"
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/docker/mos/compose/stacks":
			answer = `[{"name":"Web","running":true}]`
		case r.URL.Path == "/api/v1/docker/mos/compose/templates":
			answer = `{"installed":[],"removed":[]}`
		case r.Method != "GET":
			mosB.mu.Lock()
			mosB.calls = append(mosB.calls, r.Method+" "+r.URL.Path)
			mosB.mu.Unlock()
			answer = `{}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(answer))}, nil
	})
	b.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", stacks)
	must(t, b.s.Federation.Inventory.Unlock("fixture"))
	b.s.Write = inventory.WithTransport("http://127.0.0.1/api/v1", stacks)
	must(t, b.s.Write.Unlock("fixture"))
	must(t, b.s.saveDeployAllowed(true))
	// A move record for the Compose project "db".
	profiles, _ := json.Marshal([]Profile{{ID: composeID(a.id.NodeID, "db"), Kind: "compose", Name: "db", Peers: []string{a.id.NodeID},
		Data: filepath.Join(b.s.Config.PoolMountPath(), "nodecontrol-apps", "x"), Definition: filepath.Join(b.s.Config.PoolMountPath(), "appdata", "compose_db", "compose.yaml"),
		Template: filepath.Join(b.s.Config.StateDir, "templates", "t.yaml"), Guest: migration.Guest{Memory: 1, Archive: 1, Expanded: 1, Network: "guestnet"}}})
	must(t, os.WriteFile(filepath.Join(b.s.Config.StateDir, "profiles.json"), profiles, 0o600))

	for _, c := range []struct{ name, yaml, why string }{
		{"web", testYAML, "a Compose project named web exists here"},
		{"Web", testYAML, "lower-case"},
		{"WEB", testYAML, "lower-case"},
		{"web.app", testYAML, "lower-case"},
		{"w", testYAML, "lower-case"},
		{strings.Repeat("w", 64), testYAML, "lower-case"},
		{"app", "name: compose_web\n" + testYAML, "top-level name:"},
		{"app", testYAML + "\"name\": compose_web\n", "top-level name:"},
		{"app", "\ufeffname: compose_web\n" + testYAML, "top-level name:"},
		{"db", testYAML, "move record for a project named db"},
		{"DB", testYAML, "lower-case"},
	} {
		got := deployTo(t, a, b, c.name, c.yaml)
		if got.Created || !strings.Contains(got.Message, c.why) {
			t.Fatalf("%q: %+v", c.name, got)
		}
	}
	if seen := mosB.seen(); seen != "" {
		t.Fatalf("MOS was asked to change something: %s", seen)
	}
	// An indented name: (a service's) is not the project name.
	if got := deployTo(t, a, b, "app", "services:\n  web:\n    image: example/web:1\n    labels:\n      name: x\n"); !got.Created {
		t.Fatalf("indented name: refused: %+v", got)
	}

	// Workload controls off: refused, and MOS is not asked.
	b.s.Write.Forget()
	before := mosB.seen()
	for i := 0; i < 20; i++ {
		if got := deployTo(t, a, b, "app2", testYAML); got.Created || !strings.Contains(got.Message, "workload controls are off") {
			t.Fatalf("controls off: %+v", got)
		}
	}
	if mosB.seen() != before {
		t.Fatal("MOS was called with workload controls off")
	}
	// Twenty refusals for one reason make one entry, and none of them is
	// kept in the request record.
	n := 0
	for _, e := range recorded(recordB) {
		if strings.HasPrefix(e, "deploy-received:") && strings.Contains(e, "workload controls are off") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d entries for one repeated refusal:\n%s", n, strings.Join(recorded(recordB), "\n"))
	}
	var done requestsFile
	_ = readJSON(filepath.Join(b.s.Config.StateDir, deployRequests), 256<<10, &done)
	// Kept per request ID (and bounded): the answers that needed MOS's list,
	// so a resend gets the same answer; never the refusals before that.
	if len(done.Done) != 3 {
		t.Fatalf("request record holds %d entries, want web, db and app: %+v", len(done.Done), done.Done)
	}
	for _, a := range done.Done {
		if strings.Contains(a.Message, "workload controls are off") || strings.Contains(a.Message, "lower-case") || strings.Contains(a.Message, "top-level name:") {
			t.Fatalf("a refusal that needs nothing from MOS was kept: %+v", a)
		}
	}
}

// Deploy and terminal requests are refused without a signature.
func TestDeployAndTerminalNeedASignature(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	link(t, a, b)
	must(t, b.s.saveDeployAllowed(true))
	body, _ := json.Marshal(DeployRequest{RequestID: uuid.NewString(), Name: "web", YAML: testYAML})
	if code, msg, _ := deliver(b, a.id.NodeID, "deploy", body, ""); code != http.StatusForbidden {
		t.Fatalf("unsigned deploy: %d %s", code, msg)
	}
	if code, msg, _ := deliver(b, a.id.NodeID, "terminal", []byte(`{"command":"uptime"}`), ""); code != http.StatusForbidden {
		t.Fatalf("unsigned terminal: %d %s", code, msg)
	}
}

// Every YAML form the review found that a text search let through, each
// read by Compose as a top-level name: (CANDFIX round 2, R-05). The agent
// accepts only plain top-level keys at the start of a line.
var hiddenNames = []string{
	" name: compose_web\n services:\n  web:\n   image: x\n", // indented top level
	"{name: compose_web, services: {web: {image: x}}}\n",    // flow root
	"{\"name\": \"compose_web\", \"services\": {}}\n",       // JSON root
	"? name\n: compose_web\nservices: {}\n",                 // explicit key
	"!!str name: compose_web\nservices: {}\n",               // tag on the key
	"&a name: compose_web\nservices: {}\n",                  // anchor on the key
	"\"n\\x61me\": compose_web\nservices: {}\n",             // escaped quoted key
	"\"\\u006eame\": compose_web\nservices: {}\n",           // escaped quoted key
	"<<: {name: compose_web}\nservices: {}\n",               // merge key
	"x-ext: &ext {name: compose_web}\n<<: *ext\nservices: {}\n",
	"services: {}\rname: compose_web\r",      // bare CR
	"services: {}\u0085name: compose_web\n",  // NEL
	"services: {}\u2028name: compose_web\n",  // line separator
	"services: {}\u2029name: compose_web\n",  // paragraph separator
	"--- {name: compose_web}\n",              // flow root after the marker
	"services: {}\n---\nname: compose_web\n", // a second document
	"%YAML 1.2\n---\nname: compose_web\n",    // directive
	"\tname: compose_web\n",                  // tab
}

func TestComposeTopLevelShape(t *testing.T) {
	for _, y := range hiddenNames {
		if why := deployProblem("app", y); !strings.Contains(why, "top-level name:") {
			t.Errorf("accepted %q: %q", y, why)
		}
	}
	for _, y := range []string{
		testYAML,
		"# a comment\n---\nservices:\n  web:\n    image: x\n    labels:\n      name: x\n",
		"services:\r\n  web:\r\n    image: x\r\n",
		"\ufeffservices: {web: {image: x}}\nvolumes: {}\n",
		"x-common: &c\n  restart: always\nservices:\n  web:\n    <<: *c\n    image: x\n",
		"services:\n  web:\n    image: x\n    command: |\n      echo name: x\n",
	} {
		if why := deployProblem("app", y); why != "" {
			t.Errorf("refused %q: %s", y, why)
		}
	}
}
