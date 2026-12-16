package control

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

// olderServer answers every request as a 0.9.20 server answers one it does
// not know, through a stand-in transport: no network port is used.
func olderServer(a testPeer, code int, body string) {
	client := &http.Client{Transport: browserMOS(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
		}
		return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"text/plain; charset=utf-8"}}, Body: io.NopCloser(strings.NewReader(body + "\n")), Request: r}, nil
	})}
	a.s.clientFor = func(string) (*http.Client, string, error) { return client, "https://older.invalid/v1/control/", nil }
}

// A linked server on 0.9.20 or older passes a request it does not know to
// its move handler: 404, or 409 "local write authority locked" when its
// workload controls are off. The sender says the server is too old instead
// (candidate review M-09).
func TestAnOlderServerIsNamedAsOlder(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	link(t, a, b)
	for _, c := range []struct {
		code int
		body string
		path string
		want string
	}{
		{404, "404 page not found", "terminal", "runs an older MOS NodeControl"},
		{409, "local write authority locked", "deploy", "runs an older MOS NodeControl"},
		{409, "local write authority locked", "maintenance-ticket", "runs an older MOS NodeControl"},
		{404, "404 page not found", "tags", "runs an older MOS NodeControl"},
		{409, "something else", "deploy", "peer refused: something else"},
		// A server error is no refusal: the request may have been taken.
		{502, "the other server could not be reached: connection reset", "command", "no answer from the other server that can be relied on (HTTP 502: the other server could not be reached: connection reset)"},
		{503, "", "maintenance", "no answer from the other server that can be relied on (HTTP 503)"},
		{500, "failed", "deploy", "no answer from the other server that can be relied on (HTTP 500: failed)"},
	} {
		olderServer(a, c.code, c.body)
		var out map[string]any
		err := a.s.rpc(context.Background(), b.id.NodeID, c.path, struct{}{}, &out)
		if err == nil || !strings.Contains(err.Error(), c.want) || (c.code >= 500 && strings.Contains(err.Error(), "refused")) {
			t.Fatalf("%s %d %q: %v", c.path, c.code, c.body, err)
		}
	}
}

// A deploy to an older server says so, and not that the project may still
// have been created there (CANDFIX round 2, R-12).
func TestDeployToAnOlderServer(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	link(t, a, b)
	olderServer(a, 409, "local write authority locked")
	must(t, a.s.sendDeploy([]string{b.id.NodeID}, "web", testYAML, false))
	var results []DeployResult
	waitFor(t, func() bool {
		a.s.deploys.mu.Lock()
		defer a.s.deploys.mu.Unlock()
		results = append([]DeployResult(nil), a.s.deploys.Results...)
		return !a.s.deploys.Running
	})
	if len(results) != 1 || results[0].Created || !strings.Contains(results[0].Message, "runs an older MOS NodeControl") || strings.Contains(results[0].Message, "may still have been created") {
		t.Fatalf("results: %+v", results)
	}
}
