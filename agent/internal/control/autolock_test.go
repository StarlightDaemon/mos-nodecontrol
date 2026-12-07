package control

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/audit"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
)

// The period of the automatic pairing lock (OL-030) is set only with the MOS
// administrator session, only to off or a period inside the limits, and each
// change is written to the activity record. Setting it never locks or
// unlocks pairing.
func TestDesktopPairAutoLockAction(t *testing.T) {
	n := newPeer(t, 5)
	claims, _ := json.Marshal(map[string]any{"id": "test-admin", "role": "admin", "exp": time.Now().Add(time.Hour).Unix()})
	session := "fixture." + wire.EncodeToString(claims) + ".valid"
	n.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(req *http.Request) (*http.Response, error) {
		code := 403
		if req.Header.Get("Authorization") == "Bearer "+session {
			code = 200
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}))
	var entries []string
	n.s.Audit = func(kind, actor, subject, detail string) {
		entries = append(entries, kind+"|"+actor+"|"+subject+"|"+detail)
	}
	invoke := func(token string, minutes *int) *httptest.ResponseRecorder {
		return callDesk(t, n.s, encryptRequest(t, n.s, desktopRequest{Action: "pair-autolock", Token: token, Minutes: minutes}))
	}
	num := func(v int) *int { return &v }
	dir := n.s.Config.StateDir
	setting := func() federation.AutoLock {
		t.Helper()
		a, err := federation.ReadAutoLock(dir)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	wasLocked := federation.PairingLocked(dir)

	if r := invoke(session+"x", num(60)); r.Code != 403 {
		t.Fatalf("without an administrator session: %d", r.Code)
	}
	if r := invoke(session, nil); r.Code == 200 {
		t.Fatal("a request without a period was accepted")
	}
	for _, bad := range []int{-1, 1, federation.AutoLockMin - 1, federation.AutoLockMax + 1} {
		if r := invoke(session, num(bad)); r.Code == 200 {
			t.Fatalf("a period of %d minutes was accepted", bad)
		}
	}
	if setting().Minutes != 0 || len(entries) != 0 {
		t.Fatalf("a refused request changed something: %+v %q", setting(), entries)
	}
	if _, err := os.Stat(filepath.Join(dir, federation.AutoLockFile)); !os.IsNotExist(err) {
		t.Fatalf("a refused request wrote the setting: %v", err)
	}

	if r := invoke(session, num(60)); r.Code != 200 {
		t.Fatalf("set: %d %s", r.Code, r.Body)
	}
	if a := setting(); a.Minutes != 60 || a.Since == 0 {
		t.Fatalf("%+v", a)
	}
	if r := invoke(session, num(0)); r.Code != 200 || setting().Minutes != 0 {
		t.Fatalf("off: %d %s %+v", r.Code, r.Body, setting())
	}
	want := []string{
		audit.PairingAutoLock + "|" + audit.Administrator + "||60 minutes",
		audit.PairingAutoLock + "|" + audit.Administrator + "||off",
	}
	if len(entries) != 2 || entries[0] != want[0] || entries[1] != want[1] {
		t.Fatalf("activity: %q", entries)
	}
	if federation.PairingLocked(dir) != wasLocked {
		t.Fatal("setting the period changed the pairing lock")
	}
}
