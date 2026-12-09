package inventory

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func TestLXCOperationFollowsMOS(t *testing.T) {
	ctx := context.Background()
	a := New("http://127.0.0.1/api/v1")
	if _, err := a.LXCOperation(ctx, "web"); err == nil || !strings.Contains(err.Error(), "connect the MOS session") {
		t.Fatal("locked session must refuse:", err)
	}
	if err := a.Unlock("synthetic"); err != nil {
		t.Fatal(err)
	}
	body, status := "", 200
	a.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || req.URL.Path != "/api/v1/lxc/containers" || req.Header.Get("Authorization") != "Bearer synthetic" {
			t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	for _, c := range []struct{ body, want string }{
		{`[{"name":"web","active_operation":"backup"},{"name":"db","active_operation":null}]`, "backup"},
		{`[{"name":"web","active_operation":null},{"name":"db","active_operation":"restore"}]`, ""},
		{`{"containers":[{"name":"web","active_operation":"snapshot"}]}`, "snapshot"},
		{`[{"name":"web","active_operation":"<script>"}]`, "operation"},
		{`[]`, ""},
	} {
		body = c.body
		if got, err := a.LXCOperation(ctx, "web"); err != nil || got != c.want {
			t.Fatalf("%s: %q %v", c.body, got, err)
		}
	}
	for _, c := range []struct {
		body   string
		status int
	}{{`not json`, 200}, {`[]`, 500}, {`null`, 200}} {
		body, status = c.body, c.status
		if _, err := a.LXCOperation(ctx, "web"); err == nil {
			t.Fatalf("%s/%d: an unreadable answer must refuse", c.body, c.status)
		}
	}
	status = 200
	if _, err := a.LXCOperation(ctx, "../x"); err == nil {
		t.Fatal("invalid name accepted")
	}
}

func TestCLIOperationFindsMOSsOwnTool(t *testing.T) {
	proc := testutil.TempDir(t)
	add := func(pid string, args ...string) {
		dir := filepath.Join(proc, pid)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	add("12", "node", "/usr/local/bin/mos-api_cli", "lxc:backup", "web", `{"compression":"xz"}`)
	add("13", "/usr/local/bin/mos-api_cli", "lxc:snapshot", "db", "nightly")
	add("14", "node", "/usr/local/bin/mos-api_cli", "hub:update")
	add("15", "bash", "-c", "mos-api_cli lxc:backup cache")
	add("self", "node", "/usr/local/bin/mos-api_cli", "lxc:backup", "other")
	for name, want := range map[string]string{"web": "lxc:backup", "db": "lxc:snapshot", "cache": "", "other": "", "web2": ""} {
		if got := CLIOperation(proc, name); got != want {
			t.Fatalf("%s: %q", name, got)
		}
	}
	if CLIOperation(filepath.Join(proc, "missing"), "web") != "" {
		t.Fatal("missing /proc")
	}
}
