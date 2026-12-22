package control

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/google/uuid"
)

// Link hints and removal suggestions (OL-027, D-066): they inform, and
// never add or remove a link by themselves.

// routeAll lets local reach each of the remotes by node ID.
func routeAll(local testPeer, remotes ...testPeer) {
	sockets := map[string]string{}
	for _, r := range remotes {
		sockets[r.id.NodeID] = r.socket
	}
	local.s.clientFor = func(id string) (*http.Client, string, error) {
		c, base, e := local.s.Federation.Client(id)
		if e != nil {
			return nil, "", e
		}
		c.Transport.(*http.Transport).DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sockets[id])
		}
		return c, base, nil
	}
}

func link(t *testing.T, a, b testPeer) {
	t.Helper()
	pair(t, a, b)
	pair(t, b, a)
}

// adminDesk returns a caller of desktop actions with a valid MOS
// administrator session, and the record the service writes.
func adminDesk(t *testing.T, n testPeer) (func(desktopRequest) *httptest.ResponseRecorder, *[]string) {
	claims, _ := json.Marshal(map[string]any{"id": "test-admin", "role": "admin", "exp": time.Now().Add(time.Hour).Unix()})
	// Installing a new login replaces the previous test transport. Give
	// each session a distinct value even inside the same wall-clock second.
	session := "fixture." + wire.EncodeToString(claims) + "." + uuid.NewString()
	n.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(req *http.Request) (*http.Response, error) {
		code := 403
		if req.Header.Get("Authorization") == "Bearer "+session {
			code = 200
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}))
	record := &[]string{}
	n.s.Audit = func(kind, actor, subject, detail string) {
		recordMu.Lock()
		*record = append(*record, kind+":"+actor+":"+subject+":"+detail)
		recordMu.Unlock()
	}
	return func(req desktopRequest) *httptest.ResponseRecorder {
		req.Token = session
		return callDesk(t, n.s, encryptRequest(t, n.s, req))
	}, record
}

func TestLinkHintsNameServersKnownToALinkedServer(t *testing.T) {
	a, b, c := newPeer(t, 1), newPeer(t, 2), newPeer(t, 3)
	link(t, a, b)
	link(t, b, c)
	routeAll(a, b)
	routeAll(b, a, c)
	got, err := a.s.LinkHints(context.Background())
	must(t, err)
	if len(got.Hints) != 1 || len(got.Unanswered) != 0 {
		t.Fatalf("hints: %+v", got)
	}
	h := got.Hints[0]
	if h.NodeID != c.id.NodeID || h.Fingerprint != c.id.Fingerprint || h.Endpoint != c.address || len(h.Via) != 1 || h.Via[0] != b.id.NodeID {
		t.Fatalf("hint: %+v", h)
	}
	// The hint added nothing.
	if peers, _ := federation.Peers(a.s.Config.StateDir); len(peers) != 1 {
		t.Fatalf("a's links: %v", peers)
	}
	// A node ID on record here under another key is not offered.
	record := map[string]any{"version": 1, "signers": map[string]string{c.id.NodeID: strings.Repeat("e", 64)}}
	raw, _ := json.Marshal(record)
	must(t, os.WriteFile(filepath.Join(a.s.Config.StateDir, SignersFile), raw, 0o600))
	if got, _ := a.s.LinkHints(context.Background()); len(got.Hints) != 0 {
		t.Fatalf("a node ID known under another key was offered: %+v", got.Hints)
	}
	must(t, os.Remove(filepath.Join(a.s.Config.StateDir, SignersFile)))
	// Once linked here, it is no longer a hint; a linked server that does not
	// answer is named.
	link(t, a, c)
	d := newPeer(t, 4)
	link(t, a, d)
	routeAll(a, b, c)
	got, err = a.s.LinkHints(context.Background())
	must(t, err)
	if len(got.Hints) != 0 || len(got.Unanswered) != 1 || got.Unanswered[0] != d.id.NodeID {
		t.Fatalf("after linking: %+v", got)
	}
}

func TestLinksAndRemovalNoticesMustBeSigned(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	link(t, a, b)
	for _, path := range []string{"links", "removal-notice"} {
		if code, _, _ := deliver(b, a.id.NodeID, path, []byte(`{}`), ""); code != http.StatusForbidden {
			t.Fatalf("%s unsigned: %d", path, code)
		}
	}
}

func TestRemovalNoticeIsASuggestionOnly(t *testing.T) {
	a, b, c := newPeer(t, 1), newPeer(t, 2), newPeer(t, 3)
	link(t, a, b)
	link(t, a, c)
	link(t, b, c)
	routeAll(a, b, c)
	routeAll(b, a, c)
	routeAll(c, a, b)
	deskA, _ := adminDesk(t, a)
	deskB, recordB := adminDesk(t, b)
	waitFor(t, func() bool { _, e := a.s.Jobs.Busy(); return e == nil })
	waitFor(t, func() bool { _, e := b.s.Jobs.Busy(); return e == nil })
	// a removes c and tells the others.
	r := deskA(reviewedRemoval(t, deskA, c, true))
	var out map[string]any
	must(t, json.Unmarshal(r.Body.Bytes(), &out))
	if r.Code != 200 || out["local"] != true || out["remote"] != true || out["told"] != float64(1) {
		t.Fatalf("remove: %d %s", r.Code, r.Body)
	}
	// b keeps its link to c and has one suggestion.
	if peers, _ := federation.Peers(b.s.Config.StateDir); len(peers) != 2 {
		t.Fatalf("b's links changed: %v", peers)
	}
	list, err := b.s.Suggestions()
	must(t, err)
	if len(list) != 1 || list[0].From != a.id.NodeID || list[0].FromPin != a.id.Fingerprint || list[0].NodeID != c.id.NodeID || list[0].Fingerprint != c.id.Fingerprint {
		t.Fatalf("suggestions: %+v", list)
	}
	if strings.Join(recorded(recordB), " ") != "removal-suggested:peer:"+c.id.Fingerprint+":"+a.id.Fingerprint {
		t.Fatalf("b's record: %v", recorded(recordB))
	}
	info, err := os.Stat(filepath.Join(b.s.Config.StateDir, SuggestionsFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("suggestions file: %v %v", info, err)
	}
	// The same notice again is not a second suggestion.
	body, _ := json.Marshal(removalNotice{NodeID: c.id.NodeID, Fingerprint: c.id.Fingerprint})
	var ok bool
	must(t, a.s.rpc(context.Background(), b.id.NodeID, "removal-notice", json.RawMessage(body), &ok))
	if list, _ := b.s.Suggestions(); len(list) != 1 {
		t.Fatalf("a repeated notice: %+v", list)
	}
	// A notice about a server not linked there, or about the sender, stores nothing.
	must(t, a.s.rpc(context.Background(), b.id.NodeID, "removal-notice", removalNotice{NodeID: b.id.NodeID, Fingerprint: b.id.Fingerprint}, &ok))
	if list, _ := b.s.Suggestions(); len(list) != 1 {
		t.Fatalf("a notice about the receiver itself: %+v", list)
	}
	// The ctl view.
	w := httptest.NewRecorder()
	b.s.ServeSuggestions(w, httptest.NewRequest("GET", "/suggestions", nil))
	if !strings.Contains(w.Body.String(), c.id.Fingerprint) {
		t.Fatalf("served: %s", w.Body)
	}
	// Dismiss: gone, recorded, the link stays.
	if r := deskB(desktopRequest{Action: "suggestion-dismiss", ID: list[0].ID}); r.Code != 200 {
		t.Fatalf("dismiss: %d %s", r.Code, r.Body)
	}
	if list, _ := b.s.Suggestions(); len(list) != 0 {
		t.Fatalf("after dismiss: %+v", list)
	}
	if !strings.Contains(strings.Join(recorded(recordB), " "), "removal-dismissed:administrator:"+c.id.Fingerprint+":") {
		t.Fatalf("b's record: %v", recorded(recordB))
	}
	if r := deskB(desktopRequest{Action: "suggestion-dismiss", ID: list[0].ID}); r.Code != 409 {
		t.Fatalf("dismissing twice: %d", r.Code)
	}
	if peers, _ := federation.Peers(b.s.Config.StateDir); len(peers) != 2 {
		t.Fatalf("b's links changed: %v", peers)
	}
	// Removing the server here drops a waiting suggestion about it.
	must(t, a.s.rpc(context.Background(), b.id.NodeID, "removal-notice", removalNotice{NodeID: c.id.NodeID, Fingerprint: c.id.Fingerprint}, &ok))
	if r := deskB(reviewedRemoval(t, deskB, c, false)); r.Code != 200 || strings.Contains(r.Body.String(), "told") {
		t.Fatalf("remove on b: %d %s", r.Code, r.Body)
	}
	raw, _ := os.ReadFile(filepath.Join(b.s.Config.StateDir, SuggestionsFile))
	if strings.Contains(string(raw), c.id.Fingerprint) {
		t.Fatalf("suggestion kept after removal: %s", raw)
	}
}

// recordMu guards every adminDesk record: a server's own goroutines (a
// remote action after its wait, a deploy) write to it while a test reads.
var recordMu sync.Mutex

// recorded is a copy of an adminDesk record, read under recordMu.
func recorded(record *[]string) []string {
	recordMu.Lock()
	defer recordMu.Unlock()
	return append([]string(nil), *record...)
}
