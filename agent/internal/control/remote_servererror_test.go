package control

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// A restart, shutdown or update whose request went out and was answered with
// a server error may still be carried out there: the asking server's record
// says so, and never that the other server refused it.
func TestRemoteRequestAnsweredWithAServerErrorIsNotRecordedAsRefused(t *testing.T) {
	x := newRemoteBox(t)
	var mu sync.Mutex
	var record []string
	x.a.s.Audit = func(kind, actor, subject, detail string) {
		mu.Lock()
		record = append(record, kind+":"+actor+":"+detail)
		mu.Unlock()
	}
	// The ticket is fetched from the real server; the request itself meets a
	// network process whose connection broke after it went out.
	real := x.a.s.clientFor
	x.a.s.clientFor = func(node string) (*http.Client, string, error) {
		c, base, err := real(node)
		if err != nil {
			return nil, "", err
		}
		inner := c.Transport
		c.Transport = relayFunc(func(r *http.Request) (*http.Response, error) {
			if !strings.HasSuffix(r.URL.Path, "/maintenance") {
				return inner.RoundTrip(r)
			}
			if r.Body != nil {
				_, _ = io.Copy(io.Discard, r.Body)
			}
			return &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{"Content-Type": {"text/plain; charset=utf-8"}},
				Body: io.NopCloser(strings.NewReader("the other server could not be reached: connection reset\n")), Request: r}, nil
		})
		return c, base, nil
	}
	for _, action := range []string{remoteReboot, remoteUpdate} {
		mu.Lock()
		record = nil
		mu.Unlock()
		a, err := x.send(t, action)
		if err == nil || a.Accepted || !strings.Contains(err.Error(), "may still") || strings.Contains(err.Error(), "refused") {
			t.Fatalf("%s answered with a server error: %+v %v", action, a, err)
		}
		mu.Lock()
		got := append([]string(nil), record...)
		mu.Unlock()
		want := "remote-sent:administrator:" + action + " sent, no answer: it may still be carried out"
		if len(got) != 1 || got[0] != want {
			t.Fatalf("%s: the asking server's record: %q", action, got)
		}
	}
}
