package control

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/dockercheck"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
)

func TestDockerCheckRequiresLocalAdministrator(t *testing.T) {
	a, b := twoPaired(t)
	a.s.Write.Forget()
	desk, log := adminDesk(t, a)
	req := desktopRequest{Action: "docker-check", Ref: "docker/sample"}
	calls := 0
	fail, expire := false, false
	id := strings.Repeat("b", 64)
	a.s.dockerCheck = dockercheck.Probe{
		Read: func(string) ([]byte, error) { return nil, errors.New("private-file") },
		Run: func(ctx context.Context, args ...string) (string, error) {
			calls++
			if _, ok := ctx.Deadline(); !ok || len(args) < 4 || args[2] != "container" {
				t.Fatal("unexpected probe")
			}
			if fail {
				return "private-detail", errors.New("private-error")
			}
			switch args[3] {
			case "inspect":
				return `{"id":"` + id + `","name":"/sample","reference":"image","image":"sha256:` + id + `","status":"exited","exit":{"code":1,"oom":false,"noError":true},"start":"before","end":"now","managed":true,"compose":false,"attached":false,"mounts":[],"ports":{}}`, nil
			case "ls":
				return id, nil
			case "diff":
				if expire {
					a.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(*http.Request) (*http.Response, error) {
						return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("private-revocation"))}, nil
					}))
				}
				return "private-change", nil
			}
			t.Fatal("unexpected Docker operation")
			return "", nil
		},
	}
	if w := callDesk(t, a.s, encryptRequest(t, a.s, req)); w.Code != 403 {
		t.Fatal("anonymous check admitted")
	}
	if code, _ := requestAccess(t, a, b, "docker-check", map[string]string{"ref": req.Ref}); code == 200 {
		t.Fatal("peer check admitted")
	}
	for _, invalid := range []desktopRequest{
		{Ref: "lxc/sample"}, {Ref: "docker/../sample"}, {Ref: "docker/-sample"},
		{Ref: req.Ref, ID: b.id.NodeID}, {Ref: req.Ref, Nodes: []string{b.id.NodeID}},
		{Ref: req.Ref, Endpoint: b.address}, {Ref: req.Ref, Command: Command{Operation: "start"}},
		{Ref: req.Ref, On: true}, {Ref: req.Ref, VM: &vmRequest{Name: "sample"}},
	} {
		invalid.Action = req.Action
		if w := desk(invalid); w.Code != 409 || strings.Contains(w.Body.String(), "sample") {
			t.Fatalf("mixed or invalid selector returned %d", w.Code)
		}
	}
	a.s.dockerGate.Lock()
	w := desk(req)
	a.s.dockerGate.Unlock()
	if w.Code != 409 || calls != 0 {
		t.Fatal("invalid, concurrent or peer request started a check")
	}
	events := len(*log)
	if w = desk(req); w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(w.Body.String(), `"state":"stopped"`) || !strings.Contains(w.Body.String(), `"subject":"Last exit","status":"blocked"`) || strings.Contains(w.Body.String(), id) ||
		strings.Contains(w.Body.String(), "private-") || strings.Contains(w.Body.String(), "sample") {
		t.Fatal("missing report or leaked local data", w.Code)
	}
	fail = true
	if w = desk(req); w.Code != 409 || strings.Contains(w.Body.String(), "private-") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("probe error disclosed detail")
	}
	fail, expire = false, true
	if w = desk(req); w.Code != 403 || strings.Contains(w.Body.String(), "private-") || strings.Contains(w.Body.String(), "checks") {
		t.Fatal("results survived administrator session revocation")
	}
	if len(*log) != events || a.s.Write.Available() {
		t.Fatal("local read produced a task, activity event or write access")
	}
}
