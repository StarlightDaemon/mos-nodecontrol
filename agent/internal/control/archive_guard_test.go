package control

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/artifact"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/google/uuid"
)

func transferPath(t *testing.T, n testPeer, g migration.Grant, ext string) string {
	t.Helper()
	d, err := mos.OpenPoolDir(n.s.Config.MountInfoPath, n.s.Config.PoolMountPath(), "transfers")
	must(t, err)
	defer d.Close()
	return filepath.Join(n.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers", stageKey(g)+ext)
}

type delayedArchive struct {
	io.Reader
	change func()
	closed bool
}

func (r *delayedArchive) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 && r.change != nil {
		r.change()
		r.change = nil
	}
	return n, err
}
func (r *delayedArchive) Close() error { r.closed = true; return nil }

func TestArchiveReceiverLockedDuringRead(t *testing.T) {
	a, b, _, workload, ops := grantHosts(t)
	data := []byte("a complete archive")
	g := stagedArchive(t, b, a, workload, data, nil)
	sum := sha256.Sum256(data)
	o := grantOffer(a, b, workload, 2)
	o.Grant = g
	o.Grant.Digest = hex.EncodeToString(sum[:])
	o.Manifest = artifact.Manifest{Length: int64(len(data)), SHA256: o.Grant.Digest}
	name := transferPath(t, a, g, ".incoming")
	must(t, os.WriteFile(name, data[:1], 0600))
	slow := &delayedArchive{Reader: strings.NewReader(string(data[1:])), change: func() {
		a.s.Write.Forget()
		must(t, a.s.Write.Unlock("fixture"))
	}}
	a.s.clientFor = relayed(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Range") != "bytes=1-" || r.Header.Get(SignatureHeader) == "" {
			t.Fatal("expected a signed resume")
		}
		headers := http.Header{}
		headers.Set("ETag", r.Header.Get("If-Match"))
		headers.Set("Content-Range", "bytes 1-17/18")
		return &http.Response{StatusCode: 206, Header: headers, ContentLength: int64(len(data) - 1), Body: slow}, nil
	})
	code, _ := sendOffer(t, a, b, "prepare", o)
	if code == http.StatusOK || slow.change != nil || !slow.closed || strings.Contains(strings.Join(*ops, ","), "prepare") {
		t.Fatal("stale download was accepted, left open or never reached the read")
	}
	got, err := os.ReadFile(name)
	if err != nil || string(got) != "a" {
		t.Fatal("stale read overwrote the verified prefix")
	}
	phase, _, _, err := a.s.ledger().Inspect(workload)
	if err != nil || phase != "" || b.s.ledger().MayStart(workload) {
		t.Fatal("ownership changed on interrupted receipt")
	}
	// A fresh signed request can resume exactly the original transaction.
	routeAll(a, b)
	if code, _ := sendOffer(t, a, b, "prepare", o); code != http.StatusOK {
		t.Fatalf("fresh request failed %d", code)
	}
	if phase, _, grant, err := a.s.ledger().Inspect(workload); err != nil || phase != "prepared" || grant != o.Grant || a.s.ledger().MayStart(workload) || b.s.ledger().MayStart(workload) {
		t.Fatal("resume lost the transaction or allowed an early start")
	}
}

type archiveResponse struct {
	http.ResponseWriter
	afterFirst func()
}

func (w *archiveResponse) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if w.afterFirst != nil && n > 0 {
		w.afterFirst()
		w.afterFirst = nil
	}
	return n, err
}

func TestArchiveChangesDuringSignedDownload(t *testing.T) {
	for _, kind := range []string{"resume", "lock", "unlock again", "revoke", "restore permission", "replace", "rewrite", "unlink", "permissions", "pool"} {
		t.Run(kind, func(t *testing.T) {
			a, b, _ := threePaired(t)
			data := []byte(strings.Repeat("x", archiveWindow+65536))
			g := stagedArchive(t, a, b, uuid.NewString(), data, nil)
			p, err := a.s.profile(g.Workload, b.id.NodeID)
			must(t, err)
			p.Guest.Archive = uint64(len(data))
			p.Guest.Expanded = p.Guest.Archive
			config, err := json.Marshal([]Profile{p})
			must(t, err)
			must(t, os.WriteFile(filepath.Join(a.s.Config.StateDir, "profiles.json"), config, 0600))
			name := transferPath(t, a, g, ".archive")
			path := "artifact/" + g.Workload + "/" + g.Transaction
			request := httptest.NewRequest("GET", "/v1/control/"+path, nil)
			request.Header.Set(SignatureHeader, signAs(t, b, a, "GET", path, nil))
			digest := sha256.Sum256(data)
			tag := "\"" + hex.EncodeToString(digest[:]) + "\""
			request.Header.Set("If-Match", tag)
			request.Header.Set("Range", "bytes=7-")
			result := httptest.NewRecorder()
			writer := &archiveResponse{result, func() {
				switch kind {
				case "lock", "unlock again":
					a.s.Write.Forget()
					if kind == "unlock again" {
						must(t, a.s.Write.Unlock("fixture"))
					}
				case "revoke", "restore permission":
					allowLink(t, a, b, federation.Permissions{})
					if kind == "restore permission" {
						allowLink(t, a, b, federation.Permissions{Inventory: true, Workloads: true})
					}
				case "replace":
					must(t, os.Rename(name, name+".old"))
					must(t, os.WriteFile(name, data, 0600))
				case "rewrite":
					// A write of the same length with an explicit timestamp change.
					must(t, os.WriteFile(name, data, 0600))
					must(t, os.Chtimes(name, time.Unix(1, 0), time.Unix(1, 0)))
				case "unlink":
					must(t, os.Remove(name))
				case "permissions":
					must(t, os.Chmod(name, 0644))
				case "pool":
					must(t, os.WriteFile(a.s.Config.MountInfoPath, nil, 0600))
				}
			}}
			a.s.Peer(b.id.NodeID, writer, request)
			if writer.afterFirst != nil || result.Code != http.StatusPartialContent || result.Header().Get("ETag") != tag || result.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("no authenticated partial download, HTTP %d", result.Code)
			}
			n := result.Body.Len()
			if kind == "resume" {
				if result.Body.String() != string(data[7:]) {
					t.Fatal("valid resume lost data")
				}
			} else if n > archiveWindow || n >= len(data)-7 || (kind == "lock" || kind == "unlock again") && n > 32<<10 {
				t.Fatalf("download continued after %s for %d total bytes", kind, n)
			}
			phase, _, _, err := a.s.ledger().Inspect(g.Workload)
			if err != nil || phase != "fenced" {
				t.Fatal("interruption altered ownership")
			}
		})
	}
}

func aliasArchive(t *testing.T, name, kind string) string {
	t.Helper()
	other := name + ".fixture"
	switch kind {
	case "hard link":
		must(t, os.Link(name, other))
	case "symlink":
		must(t, os.Rename(name, other))
		must(t, os.Symlink(other, name))
	case "shared":
		must(t, os.Chmod(name, 0640))
		other = name
	}
	return other
}

func TestArchiveRejectsUnsafeExport(t *testing.T) {
	for _, kind := range []string{"hard link", "symlink", "shared", "oversize"} {
		t.Run(kind, func(t *testing.T) {
			a, b, _ := threePaired(t)
			data := []byte("private fixture data")
			if kind == "oversize" {
				data = []byte(strings.Repeat("x", 4097))
			}
			g := stagedArchive(t, a, b, uuid.NewString(), data, nil)
			name := transferPath(t, a, g, ".archive")
			if kind != "oversize" {
				aliasArchive(t, name, kind)
			}
			path := "artifact/" + g.Workload + "/" + g.Transaction
			code, body := deliverMethod(a, "GET", b.id.NodeID, path, nil, signAs(t, b, a, "GET", path, nil))
			if code == http.StatusOK || strings.Contains(body, string(data)) || strings.Contains(body, filepath.Base(name)) {
				t.Error("served an unsafe export or disclosed its location")
			}
			phase, _, _, err := a.s.ledger().Status(g.Workload)
			if err != nil || phase != "fenced" {
				t.Fatal("source fence changed")
			}
		})
	}
}

func TestArchiveRejectsUnsafePartialDownload(t *testing.T) {
	for _, kind := range []string{"hard link", "symlink", "shared"} {
		t.Run(kind, func(t *testing.T) {
			a, b, _, workload, ops := grantHosts(t)
			routeAll(a, b)
			data := []byte("a complete archive")
			g := stagedArchive(t, b, a, workload, data, nil)
			name := transferPath(t, a, g, ".incoming")
			must(t, os.WriteFile(name, data[:1], 0600))
			other := aliasArchive(t, name, kind)
			sum := sha256.Sum256(data)
			o := grantOffer(a, b, workload, 2)
			o.Grant = g
			o.Grant.Digest = hex.EncodeToString(sum[:])
			o.Manifest = artifact.Manifest{Length: int64(len(data)), SHA256: o.Grant.Digest}
			code, answer := sendOffer(t, a, b, "prepare", o)
			if code == http.StatusOK || strings.Contains(answer, filepath.Base(name)) || strings.Contains(answer, a.s.Config.PoolMountPath()) {
				t.Error("accepted unsafe staging or reported its private location")
			}
			got, err := os.ReadFile(other)
			if err != nil || string(got) != "a" {
				t.Error("changed a refused partial download")
			}
			phase, _, _, err := a.s.ledger().Status(workload)
			if err != nil || phase != "" || strings.Contains(strings.Join(*ops, ","), "prepare") {
				t.Fatal("unsafe staging reached native preparation")
			}
		})
	}
}
