package control

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/alerts"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
)

// The page's notification actions need the MOS administrator session, pass
// the settings on unchanged, and say plainly when MOS takes no notice.
func TestDesktopAlertActions(t *testing.T) {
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
	var saved []alerts.Settings
	var tests int
	var failing error
	n.s.SaveAlerts = func(s alerts.Settings) error {
		if _, err := s.Normal(); err != nil {
			return err
		}
		saved = append(saved, s)
		return nil
	}
	n.s.TestAlert = func() error { tests++; return failing }
	invoke := func(req desktopRequest) *httptest.ResponseRecorder {
		return callDesk(t, n.s, encryptRequest(t, n.s, req))
	}

	want := alerts.Settings{Peers: true, Send: alerts.SendNever, PoolPercent: 90, PoolMissing: true}
	for _, action := range []string{"alerts-save", "alerts-test"} {
		if r := invoke(desktopRequest{Action: action, Token: session + "x", Alerts: &want}); r.Code != 403 {
			t.Fatalf("%s without an administrator session: %d", action, r.Code)
		}
	}
	if len(saved) != 0 || tests != 0 {
		t.Fatal("an action ran without a session")
	}
	if r := invoke(desktopRequest{Action: "alerts-save", Token: session, Alerts: &want}); r.Code != 200 || len(saved) != 1 || saved[0] != want {
		t.Fatalf("save: %d %s %+v", r.Code, r.Body, saved)
	}
	if r := invoke(desktopRequest{Action: "alerts-save", Token: session}); r.Code == 200 || len(saved) != 1 {
		t.Fatal("a save without settings was accepted")
	}
	if r := invoke(desktopRequest{Action: "alerts-save", Token: session, Alerts: &alerts.Settings{PoolPercent: 5}}); r.Code == 200 || !strings.Contains(r.Body.String(), "between 50 and 99") {
		t.Fatalf("an out-of-range limit: %d %s", r.Code, r.Body)
	}
	if r := invoke(desktopRequest{Action: "alerts-test", Token: session}); r.Code != 200 || tests != 1 {
		t.Fatalf("test notification: %d %s", r.Code, r.Body)
	}
	failing = errors.New("no such socket")
	if r := invoke(desktopRequest{Action: "alerts-test", Token: session}); r.Code == 200 || !strings.Contains(r.Body.String(), "MOS did not take the notification") {
		t.Fatalf("a failed test notification: %d %s", r.Code, r.Body)
	}
}
