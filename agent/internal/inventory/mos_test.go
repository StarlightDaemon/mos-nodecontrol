package inventory

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(q *http.Request) (*http.Response, error) { return r(q) }
func TestReadOnlyProjection(t *testing.T) {
	a := New("http://127.0.0.1/api/v1")
	if s := a.Read(context.Background()); s.Status != "locked" {
		t.Fatal(s)
	}
	if err := a.Unlock("synthetic"); err != nil {
		t.Fatal(err)
	}
	a.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || req.Header.Get("Authorization") != "Bearer synthetic" {
			t.Error("invalid read request")
		}
		body := `[{"name":"alpha","state":"running","config":"local-only"}]`
		if req.URL.Path == "/api/v1/docker/containers/json" {
			body = `{"containers":[{"Names":["/web"],"State":"running","Labels":{"com.docker.compose.project":"app","other":"local-only"}}]}`
		}
		if req.URL.Path == "/api/v1/docker/mos/compose/stacks" {
			body = `[{"name":"app","running":false}]`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	s := a.Read(context.Background())
	raw, _ := json.Marshal(s)
	if s.Status != "ok" || len(s.Items) != 3 || s.Items[0].State != "stopped" || s.Items[1].Compose != "app" || strings.Contains(string(raw), "local-only") {
		t.Fatalf("projection %s", raw)
	}
	a.Forget()
	if a.Read(context.Background()).Status != "locked" {
		t.Fatal("forget failed")
	}
}
func TestUnknownIsNotEmpty(t *testing.T) {
	for _, data := range []string{"{}", "null", `{"containers":null}`, `[{"id":"only"}]`} {
		if _, err := project("lxc", []byte(data)); err == nil {
			t.Errorf("accepted %s", data)
		}
	}
	if items, err := project("lxc", []byte("[]")); err != nil || len(items) != 0 {
		t.Fatal("valid empty list")
	}
	a := New("https://example.org/api/v1")
	if a.Unlock("synthetic") == nil {
		t.Fatal("nonlocal service accepted")
	}
}

func TestWriteContracts(t *testing.T) {
	a := New("http://127.0.0.1/api/v1")
	if a.Action(context.Background(), "lxc", "guest", "start") == nil {
		t.Fatal("accepted locked action")
	}
	if e := a.Unlock("fixture"); e != nil {
		t.Fatal(e)
	}
	for _, kind := range []string{"lxc", "docker", "compose"} {
		for _, verb := range []string{"start", "stop", "restart"} {
			path := map[string]string{"lxc": "lxc/containers", "docker": "docker/containers", "compose": "docker/mos/compose/stacks"}[kind]
			a.client.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
				if req.Method != "POST" || req.URL.Path != "/api/v1/"+path+"/guest/"+verb || req.Header.Get("Authorization") != "Bearer fixture" {
					t.Fatal(req.URL)
				}
				return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader(""))}, nil
			})
			if err := a.Action(context.Background(), kind, "guest", verb); err != nil {
				t.Fatal(err)
			}
		}
	}
	a.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("sensitive upstream text"))}, nil
	})
	if e := a.Action(context.Background(), "lxc", "guest", "start"); e == nil || !strings.Contains(e.Error(), "403") || strings.Contains(e.Error(), "sensitive") {
		t.Fatal(e)
	}
	a.Forget()
	if a.Available() {
		t.Fatal("credential retained")
	}
}

func TestLockDuringSessionValidation(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	a := WithTransport("http://127.0.0.1/api/v1", roundTrip(func(*http.Request) (*http.Response, error) {
		close(started)
		<-release
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}))
	claims := fmt.Sprintf(`{"id":"fixture","role":"admin","exp":%d}`, time.Now().Add(time.Hour).Unix())
	token := "fixture." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".fixture"
	if err := a.UseSession(token); err != nil {
		t.Fatal(err)
	}
	result := make(chan bool, 1)
	go func() { result <- a.Authorized(context.Background()) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("MOS validation did not start")
	}
	a.Forget()
	close(release)
	if <-result {
		t.Fatal("locked session authorized after delayed MOS reply")
	}
}

func TestReconnectingCannotReviveInFlightChecks(t *testing.T) {
	var a *Adapter
	token := testSession("1", "admin", "same-session")
	a = WithTransport("http://127.0.0.1/api/v1", roundTrip(func(*http.Request) (*http.Response, error) {
		a.Forget()
		if err := a.UseSession(token); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}))
	if err := a.UseSession(token); err != nil {
		t.Fatal(err)
	}
	initial := a.AccessRevision()
	if err := a.UseSession(token); err != nil || initial == 0 || a.AccessRevision() != initial {
		t.Fatal("refreshing the same session ended current access")
	}
	if a.Authorized(t.Context()) {
		t.Error("old validation accepted across a lock and unlock")
	}
	if proof, err := a.AdministratorProof(t.Context(), "test"); proof != "" || err == nil {
		t.Error("old account check accepted across a lock and unlock")
	}
	if a.AccessRevision() == initial || !a.Available() {
		t.Error("newly connected session did not get a fresh revision")
	}
}
