package control

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
	} {
		old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, c.body, c.code) }))
		a.s.clientFor = func(string) (*http.Client, string, error) { return old.Client(), old.URL + "/v1/control/", nil }
		var out map[string]any
		err := a.s.rpc(context.Background(), b.id.NodeID, c.path, struct{}{}, &out)
		old.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s %d %q: %v", c.path, c.code, c.body, err)
		}
	}
}
