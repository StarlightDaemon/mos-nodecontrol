package control

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
)

// The saved choice for workload controls (D-081).

// keepOnHost gives n a MOS stand-in that accepts session as an
// administrator, starts n without any session, and records n's activity.
func keepOnHost(t *testing.T, n testPeer) (session string, invoke func(desktopRequest) *httptest.ResponseRecorder, recorded func() []string) {
	t.Helper()
	claims, _ := json.Marshal(map[string]any{"id": "test-admin", "role": "admin", "exp": time.Now().Add(time.Hour).Unix()})
	session = "fixture." + wire.EncodeToString(claims) + ".valid"
	transport := browserMOS(func(req *http.Request) (*http.Response, error) {
		code := 403
		if req.Header.Get("Authorization") == "Bearer "+session {
			code = 200
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	})
	n.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", transport)
	n.s.Write = inventory.WithTransport("http://127.0.0.1/api/v1", transport)
	var mu sync.Mutex
	var lines []string
	n.s.Audit = func(kind, actor, subject, detail string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, kind+":"+actor+":"+subject+":"+detail)
	}
	invoke = func(req desktopRequest) *httptest.ResponseRecorder {
		if req.Token == "" {
			req.Token = session
		}
		return callDesk(t, n.s, encryptRequest(t, n.s, req))
	}
	recorded = func() []string { mu.Lock(); defer mu.Unlock(); return append([]string{}, lines...) }
	return
}

func controlStatus(t *testing.T, s *Service) map[string]any {
	t.Helper()
	r := httptest.NewRecorder()
	s.Local(r, httptest.NewRequest("POST", "/control", strings.NewReader(`{"node":"local","operation":"status"}`)))
	if r.Code != 200 {
		t.Fatalf("status: %d %s", r.Code, r.Body)
	}
	var v map[string]any
	must(t, json.Unmarshal(r.Body.Bytes(), &v))
	return v
}

func TestControlsChoiceSavedOnEnableClearedOnLock(t *testing.T) {
	a := newPeer(t, 1)
	_, invoke, recorded := keepOnHost(t, a)
	path := filepath.Join(a.s.Config.StateDir, ControlsFile)

	// A fresh install: no file, off, locked, no session.
	if _, err := os.Stat(path); !os.IsNotExist(err) || a.s.ControlsWanted() {
		t.Fatal("a fresh install has a saved choice", err)
	}
	if v := controlStatus(t, a.s); v["controls_wanted"] != false || v["unlocked"] != false || v["session"] != false {
		t.Fatalf("fresh status: %v", v)
	}
	// An automatic enable is refused while the choice is off.
	if r := invoke(desktopRequest{Action: "discover"}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	if r := invoke(desktopRequest{Action: "enable", Auto: true}); r.Code == 200 || a.s.Write.Available() || a.s.ControlsWanted() {
		t.Fatalf("automatic enable without the saved choice: %d %s", r.Code, r.Body)
	}

	// Enable saves "on", root only.
	if r := invoke(desktopRequest{Action: "enable"}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	if !a.s.ControlsWanted() {
		t.Fatal("enable did not save the choice")
	}
	info, err := os.Stat(path)
	must(t, err)
	if info.Mode().Perm() != 0600 {
		t.Fatalf("file mode %v", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	must(t, err)
	if strings.Contains(string(raw), "fixture") || strings.Contains(string(raw), "valid") {
		t.Fatalf("the session reached the disk: %s", raw)
	}
	if v := controlStatus(t, a.s); v["controls_wanted"] != true || v["unlocked"] != true || v["session"] != true {
		t.Fatalf("status after enable: %v", v)
	}

	// The agent restarts: a new service object on the same state folder
	// remembers the choice, and holds no session.
	again := &Service{Config: a.s.Config, Federation: a.s.Federation, NodeID: a.s.NodeID, Write: inventory.New("http://127.0.0.1/api/v1"), Jobs: a.s.Jobs}
	if !again.ControlsWanted() || again.Write.Available() {
		t.Fatal("the choice did not survive the restart, or controls came on by themselves")
	}

	// Lock saves "off", and an automatic enable is refused from then on.
	if r := invoke(desktopRequest{Action: "lock"}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	if a.s.ControlsWanted() || a.s.Write.Available() {
		t.Fatal("lock left the choice on or controls unlocked")
	}
	if r := invoke(desktopRequest{Action: "enable", Auto: true}); r.Code == 200 || !strings.Contains(r.Body.String(), "locked") || a.s.Write.Available() {
		t.Fatalf("automatic enable after lock: %d %s", r.Code, r.Body)
	}

	// Enable again by hand, then automatically after the session is gone.
	if r := invoke(desktopRequest{Action: "enable"}); r.Code != 200 {
		t.Fatal(r.Body.String())
	}
	a.s.Write.Forget()
	if r := invoke(desktopRequest{Action: "enable", Auto: true}); r.Code != 200 || !a.s.Write.Available() {
		t.Fatalf("automatic enable with the choice on: %d %s", r.Code, r.Body)
	}
	got := strings.Join(recorded(), "\n")
	want := strings.Join([]string{
		audit.ControlsEnabled + ":administrator::",
		audit.ControlsDisabled + ":administrator::",
		audit.ControlsEnabled + ":administrator::",
		audit.ControlsEnabled + ":administrator::automatic",
	}, "\n")
	if got != want {
		t.Fatalf("activity:\n%s\nwant:\n%s", got, want)
	}
	// The automatic mark fits the record's vocabulary.
	if e, ok := audit.Clean(audit.Entry{Kind: audit.ControlsEnabled, Actor: audit.Administrator, Detail: controlsAutomatic}); !ok || e.Detail != controlsAutomatic {
		t.Fatalf("cleaned entry: %+v %v", e, ok)
	}
}

func TestControlsChoiceAbsentOrDamagedIsOff(t *testing.T) {
	a := newPeer(t, 1)
	path := filepath.Join(a.s.Config.StateDir, ControlsFile)
	for _, content := range []string{"", "{", `{"version":1,"wanted":"yes"}`, `{"version":1}`, strings.Repeat(" ", 2048) + `{"version":1,"wanted":true}`} {
		must(t, os.WriteFile(path, []byte(content), 0600))
		if a.s.ControlsWanted() {
			t.Fatalf("%q reads as on", content)
		}
	}
	must(t, os.WriteFile(path, []byte(`{"version":1,"wanted":true}`), 0600))
	if !a.s.ControlsWanted() {
		t.Fatal("a valid file reads as off")
	}
	// A link in its place is not followed.
	must(t, os.Remove(path))
	other := filepath.Join(a.s.Config.StateDir, "elsewhere.json")
	must(t, os.WriteFile(other, []byte(`{"version":1,"wanted":true}`), 0600))
	must(t, os.Symlink(other, path))
	if a.s.ControlsWanted() {
		t.Fatal("followed a link")
	}
	if ControlsWanted("") {
		t.Fatal("no state folder reads as on")
	}
}

// The saved choice grants nothing: without a session this server refuses a
// linked server's workload request exactly as before.
func TestControlsChoiceWithoutSessionRefusesPeers(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	must(t, b.s.saveControlsWanted(true))
	b.s.Write.Forget()
	for _, op := range []string{"start", "stop", "restart"} {
		body, _ := json.Marshal(Command{Node: b.id.NodeID, Operation: op, Kind: "lxc", Name: "guest"})
		r := httptest.NewRecorder()
		a.s.Local(r, httptest.NewRequest("POST", "/control", bytes.NewReader(body)))
		if r.Code == 200 || !strings.Contains(r.Body.String(), "administrator control is locked on this server") {
			t.Fatalf("%s with the choice on and no session: %d %s", op, r.Code, r.Body)
		}
	}
	if b.s.Write.Available() || b.s.Write.Authorized(t.Context()) {
		t.Fatal("the saved choice unlocked controls")
	}
	// The peer's view of b says so: wanted, but locked.
	body, _ := json.Marshal(Command{Node: b.id.NodeID, Operation: "status"})
	r := httptest.NewRecorder()
	a.s.Local(r, httptest.NewRequest("POST", "/control", bytes.NewReader(body)))
	var v map[string]any
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &v) != nil || v["controls_wanted"] != true || v["unlocked"] != false {
		t.Fatalf("b's status through a: %d %s", r.Code, r.Body)
	}
}
