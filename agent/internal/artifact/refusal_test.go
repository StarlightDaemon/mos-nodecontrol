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

// These tests feed Receive and Verify one wrong input each and check the
// refusal, against a control case that is otherwise accepted. After every
// refusal the staging folder holds only the staging file, and that file holds
// what it held before (or nothing, after a digest failure).

var sample = []byte("sample archive bytes for the refusal table")

func sampleManifest() Manifest {
	return Manifest{int64(len(sample)), fmt.Sprintf("%x", sha256.Sum256(sample))}
}

// answer is what the fake source sends for one request.
type answer struct {
	status   int
	etag     string // "" means the quoted digest
	encoding string
	length   int64 // -1 means the length of body
	rng      string
	body     []byte
	location string
}

// exchange is one Receive against a fake source that answers from a script
// and records every URL it was asked for.
type exchange struct {
	asked []string
	heads []http.Header
}

func (x *exchange) client(m Manifest, answers func(start int64) answer) *http.Client {
	return &http.Client{Transport: roundTrip(func(q *http.Request) (*http.Response, error) {
		x.asked = append(x.asked, q.URL.String())
		x.heads = append(x.heads, q.Header.Clone())
		var start int64
		if r := q.Header.Get("Range"); r != "" {
			fmt.Sscanf(r, "bytes=%d-", &start)
		}
		a := answers(start)
		if q.URL.Host != "source.invalid" {
			a = answer{status: 200, body: sample[start:], length: -1}
		}
		r := &http.Response{StatusCode: a.status, Header: make(http.Header), Request: q}
		if a.etag == "" {
			r.Header.Set("ETag", fmt.Sprintf("%q", m.SHA256))
		} else {
			r.Header.Set("ETag", a.etag)
		}
		if a.encoding != "" {
			r.Header.Set("Content-Encoding", a.encoding)
		}
		if a.rng != "" {
			r.Header.Set("Content-Range", a.rng)
		}
		if a.location != "" {
			r.Header.Set("Location", a.location)
		}
		r.ContentLength = a.length
		if a.length < 0 {
			r.ContentLength = int64(len(a.body))
		}
		r.Body = io.NopCloser(bytes.NewReader(a.body))
		return r, nil
	})}
}

// honest is the source's correct answer for a request starting at start.
func honest(start int64) answer {
	if start == 0 {
		return answer{status: 200, body: sample, length: -1}
	}
	return answer{status: 206, body: sample[start:], length: -1,
		rng: fmt.Sprintf("bytes %d-%d/%d", start, len(sample)-1, len(sample))}
}

// staging opens a staging file in a folder of its own holding prefix, read
// and write from offset 0, as a resumed task reopens it.
func staging(t *testing.T, prefix []byte) (string, *os.File) {
	t.Helper()
	dir := testutil.TempDir(t)
	path := filepath.Join(dir, "stage")
	if err := os.WriteFile(path, prefix, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return dir, f
}

// onlyStaging checks that the folder holds the staging file alone, with want.
func onlyStaging(t *testing.T, dir string, want []byte) {
	t.Helper()
	names, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0].Name() != "stage" {
		t.Fatalf("staging folder holds %v", names)
	}
	got, err := os.ReadFile(filepath.Join(dir, "stage"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("staging file holds %q, want %q", got, want)
	}
}

func TestReceiveRefusals(t *testing.T) {
	good := sampleManifest()
	partial := sample[:7]
	cases := []struct {
		name    string
		m       Manifest
		prefix  []byte
		answers func(int64) answer
		accept  bool
		kept    []byte // staging content after the call
		fetches int    // requests the source must have seen
	}{
		{name: "control: whole archive", m: good, answers: honest, accept: true, kept: sample, fetches: 1},
		{name: "control: resumed from a reopened partial file", m: good, prefix: partial, answers: honest, accept: true, kept: sample, fetches: 1},
		{name: "control: already complete, nothing fetched", m: good, prefix: sample, answers: honest, accept: true, kept: sample},

		// A manifest that cannot name exactly one archive must not start a transfer.
		{name: "digest in capitals", m: Manifest{good.Length, strings.ToUpper(good.SHA256)}, answers: honest},
		{name: "digest too short", m: Manifest{good.Length, good.SHA256[:62]}, answers: honest},
		{name: "digest with one character more", m: Manifest{good.Length, good.SHA256 + "0"}, answers: honest},
		{name: "digest not hexadecimal", m: Manifest{good.Length, "zz" + good.SHA256[2:]}, answers: honest},
		{name: "zero length", m: Manifest{0, fmt.Sprintf("%x", sha256.Sum256(nil))}, prefix: []byte{}, answers: honest},
		// A staging file longer than the archive is not this archive's partial.
		{name: "staging longer than the archive", m: good, prefix: append(append([]byte{}, sample...), 'x'), answers: honest},

		// The answer must be the archive named in the grant, sent as is.
		{name: "other entity tag", m: good, answers: func(s int64) answer { a := honest(s); a.etag = `"` + strings.Repeat("0", 64) + `"`; return a }},
		{name: "compressed in transit", m: good, answers: func(s int64) answer { a := honest(s); a.encoding = "gzip"; return a }},
		{name: "announced length differs", m: good, answers: func(s int64) answer { a := honest(s); a.length = int64(len(sample)) + 1; return a }},
		{name: "status other than 200", m: good, answers: func(s int64) answer { a := honest(s); a.status = 203; return a }},
		// A redirect could fetch bytes from somewhere other than the authenticated source.
		{name: "redirect", m: good, answers: func(int64) answer {
			return answer{status: 302, location: "https://elsewhere.invalid/artifact", length: 0}
		}},

		// A resume must continue at the byte asked for; the part already received is kept.
		{name: "resume answered with 200", m: good, prefix: partial, kept: partial, answers: func(s int64) answer { a := honest(s); a.status = 200; return a }},
		{name: "resume with another range", m: good, prefix: partial, kept: partial, answers: func(s int64) answer {
			a := honest(s)
			a.rng = fmt.Sprintf("bytes %d-%d/%d", s, len(sample)-1, len(sample)+1)
			return a
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prefix := c.prefix
			if prefix == nil {
				prefix = []byte{}
			}
			dir, f := staging(t, prefix)
			var x exchange
			err := Receive(context.Background(), x.client(c.m, c.answers), "https://source.invalid/artifact", f, c.m)
			if c.accept != (err == nil) {
				t.Fatalf("accepted=%v, error %v", err == nil, err)
			}
			kept := c.kept
			if kept == nil {
				kept = prefix
			}
			onlyStaging(t, dir, kept)
			for _, u := range x.asked {
				if u != "https://source.invalid/artifact" {
					t.Fatalf("asked %s", u)
				}
			}
			if c.fetches != 0 && len(x.asked) != c.fetches {
				t.Fatalf("asked %d times, want %d", len(x.asked), c.fetches)
			}
			for _, h := range x.heads {
				if h.Get("Accept-Encoding") != "identity" {
					t.Fatalf("Accept-Encoding %q", h.Get("Accept-Encoding"))
				}
			}
			if !c.accept && c.m.Length <= 0 || !c.accept && c.m != good {
				if len(x.asked) != 0 {
					t.Fatal("an invalid manifest reached the source")
				}
			}
		})
	}
}

func TestReceiveRefusesAFolderAsStaging(t *testing.T) {
	// Only a regular file may receive the archive.
	dir := testutil.TempDir(t)
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var x exchange
	if Receive(context.Background(), x.client(sampleManifest(), honest), "https://source.invalid/artifact", f, sampleManifest()) == nil {
		t.Fatal("a folder was accepted as staging")
	}
	if len(x.asked) != 0 {
		t.Fatal("the source was asked")
	}
	if names, _ := os.ReadDir(dir); len(names) != 0 {
		t.Fatalf("folder holds %v", names)
	}
}

func TestVerifyRefusals(t *testing.T) {
	good := sampleManifest()
	cases := []struct {
		name    string
		content []byte
		m       Manifest
		accept  bool
	}{
		{"control", sample, good, true},
		// The archive must be exactly as long as approved.
		{"longer file", append(append([]byte{}, sample...), 'x'), good, false},
		{"shorter file", sample[:len(sample)-1], Manifest{good.Length, fmt.Sprintf("%x", sha256.Sum256(sample[:len(sample)-1]))}, false},
		// The bytes must be the approved bytes.
		{"other bytes", bytes.ToUpper(sample), good, false},
		// A manifest that names no archive verifies nothing, not even an empty file.
		{"zero length", []byte{}, Manifest{0, fmt.Sprintf("%x", sha256.Sum256(nil))}, false},
		{"digest in capitals", sample, Manifest{good.Length, strings.ToUpper(good.SHA256)}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir, f := staging(t, c.content)
			if err := Verify(f, c.m); c.accept != (err == nil) {
				t.Fatalf("accepted=%v, error %v", err == nil, err)
			}
			onlyStaging(t, dir, c.content)
		})
	}
	t.Run("folder", func(t *testing.T) {
		// Only a regular file is an archive.
		dir := testutil.TempDir(t)
		f, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if Verify(f, Manifest{1, good.SHA256}) == nil {
			t.Fatal("a folder was verified")
		}
	})
}
