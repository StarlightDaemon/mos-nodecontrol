package inventory

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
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
		if req.URL.Path == "/api/v1/docker/containers" {
			body = `{"containers":[{"Names":["/web"],"State":"running","Labels":{"com.docker.compose.project":"app","other":"local-only"}}]}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	s := a.Read(context.Background())
	raw, _ := json.Marshal(s)
	if s.Status != "ok" || len(s.Items) != 2 || s.Items[0].Compose != "app" || strings.Contains(string(raw), "local-only") {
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
