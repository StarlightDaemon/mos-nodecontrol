package inventory

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const archived = `{"filename":"private-first.tar.xz","created":"2026-01-01T00:00:00.000Z","size":123,"size_human":"123 B"}`

func TestLXCBackupListBoundedAndPrivate(t *testing.T) {
	second := strings.Replace(archived, "first", "second", 1)
	pair := "[" + archived + "," + second + "]"
	list := parseBackupList([]byte(pair))
	if n, ok := list.Listed(); n != 2 || !ok {
		t.Fatal("valid listing")
	}
	if got := parseBackupList([]byte("[" + strings.Replace(second, "123 B", "local units", 1) + "," + archived + "]")); got != list {
		t.Fatal("order or localization changed review")
	}
	raw, err := json.Marshal(list)
	if err != nil || string(raw) != "{}" || strings.Contains(fmt.Sprintf("%v %+v %#v", list, list, list), "private-first") {
		t.Fatal("private backup detail escaped")
	}
	if n, ok := parseBackupList([]byte("[]")).Listed(); !ok || n != 0 {
		t.Fatal("empty list")
	}
	for _, replacement := range [][2]string{{"first", "new"}, {"123,", "124,"}, {"01-01T", "01-02T"}} {
		got := parseBackupList([]byte(strings.Replace(pair, replacement[0], replacement[1], 1)))
		if n, ok := got.Listed(); n != 2 || !ok || got == list {
			t.Fatal("same count hid changed backup")
		}
	}
	for _, bad := range []string{"", "null", "{}", "[{}]", "[null]", pair + " []", "[" + archived + "," + archived + "]",
		strings.Replace(pair, "first", "../path", 1), strings.Replace(pair, ".tar.xz", ".raw", 1),
		strings.Replace(pair, "123,", "null,", 1), strings.Replace(pair, "123,", "-1,", 1),
		strings.Replace(pair, "123,", "1.2,", 1), strings.Replace(pair, "123,", `123,"Size":234,`, 1),
		strings.Replace(pair, "2026-01", "other", 1), "[]" + strings.Repeat(" ", backupListLimit),
		"[" + strings.Repeat(archived+",", 1024) + archived + "]"} {
		if got := parseBackupList([]byte(bad)); got != (BackupList{}) {
			t.Fatal("invalid backup metadata")
		}
	}
}

func TestLXCBackupListSessionAndScope(t *testing.T) {
	var calls int
	var mode string
	a := New("http://127.0.0.1/api/v1")
	a.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "GET" || r.URL.RequestURI() != "/api/v1/lxc/containers/guest-a/backups" || r.Header.Get("Authorization") != "Bearer synthetic" {
			t.Fatal("unexpected request")
		}
		res := &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[" + archived + "]"))}
		switch mode {
		case "locked":
			a.Forget()
		case "restored":
			a.Forget()
			if err := a.Unlock("synthetic"); err != nil {
				t.Fatal(err)
			}
		case "refused":
			res.StatusCode = 403
		case "oversized":
			res.ContentLength = backupListLimit + 1
		case "stream":
			res.Body = io.NopCloser(strings.NewReader("[]" + strings.Repeat(" ", backupListLimit)))
		case "redirect":
			res.Header.Set("Location", "/other")
			res.StatusCode = 302
		}
		return res, nil
	})
	ctx := t.Context()
	refuse := func(ctx context.Context, name string) {
		t.Helper()
		if got := a.LXCBackups(ctx, name); got != (BackupList{}) {
			t.Fatal("untrusted response", mode)
		}
	}
	refuse(ctx, "guest-a")
	if err := a.Unlock("synthetic"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "..", "other/name", "?query", "a%2Fb", "guest-a#fragment"} {
		refuse(ctx, name)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	refuse(canceled, "guest-a")
	if calls != 0 {
		t.Fatal("unexpected MOS call")
	}
	if n, ok := a.LXCBackups(ctx, "guest-a").Listed(); !ok || n != 1 {
		t.Fatal("no backup result")
	}
	for _, mode = range []string{"redirect", "oversized", "stream", "refused", "restored", "locked"} {
		before := calls
		refuse(ctx, "guest-a")
		if calls != before+1 {
			t.Fatal("followed redirect or retried")
		}
	}
	if err := a.UseSession(testSession("id", "admin", "test")); err != nil {
		t.Fatal(err)
	}
	a.expires = time.Now().Add(-time.Minute)
	refuse(ctx, "guest-a")
}
