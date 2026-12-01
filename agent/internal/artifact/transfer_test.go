package artifact

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(q *http.Request) (*http.Response, error) { return r(q) }
func TestResumeAndIntegrity(t *testing.T) {
	data := []byte("frozen archive bytes")
	m := Manifest{int64(len(data)), fmt.Sprintf("%x", sha256.Sum256(data))}
	f, err := os.Create(filepath.Join(testutil.TempDir(t), "stage"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	round := 0
	c := &http.Client{Transport: roundTrip(func(q *http.Request) (*http.Response, error) {
		round++
		if q.Header.Get("If-Match") != fmt.Sprintf("%q", m.SHA256) {
			t.Fatal("missing validator")
		}
		r := &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: m.Length}
		r.Header.Set("ETag", q.Header.Get("If-Match"))
		switch round {
		case 1:
			r.Body = io.NopCloser(bytes.NewReader(data[:5]))
		case 2:
			if q.Header.Get("Range") != "bytes=5-" {
				t.Fatal("missing resume range")
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
		case 3:
			r.StatusCode = 206
			r.Header.Set("Content-Range", fmt.Sprintf("bytes 5-%d/%d", m.Length-1, m.Length))
			r.ContentLength -= 5
			r.Body = io.NopCloser(bytes.NewReader(data[5:]))
		case 4:
			r.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", len(data))))
		}
		return r, nil
	})}
	run := func() error { return Receive(context.Background(), c, "https://source.invalid/artifact", f, m) }
	if run() == nil || run() == nil {
		t.Fatal("interruption or incorrect range was accepted")
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil || round != 3 {
		t.Fatal("verified retry fetched again")
	}
	if err := f.Truncate(0); err != nil {
		t.Fatal(err)
	}
	if run() == nil {
		t.Fatal("corruption accepted")
	}
	s, _ := f.Stat()
	if s.Size() != 0 {
		t.Fatal("bad artifact left resumable")
	}
}
