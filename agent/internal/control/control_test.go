package control

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type testPeer struct {
	s               *Service
	id              *identity.Identity
	socket, address string
}

func newPeer(t *testing.T, index byte) testPeer {
	dir := testutil.TempDir(t)
	cfg := config.Defaults()
	cfg.StateDir = filepath.Join(dir, "state")
	cfg.PoolsRoot = dir
	cfg.LogPool = "pool"
	cfg.MountInfoPath = filepath.Join(dir, "mountinfo")
	cfg.MOSReleasePath = filepath.Join(dir, "release")
	testutil.WriteFile(t, cfg.MOSReleasePath, `{"version":"0.6.3","channel":"stable"}`)
	ident, _, e := identity.LoadOrCreate(cfg.StateDir)
	must(t, e)
	must(t, os.Mkdir(cfg.PoolMountPath(), 0700))
	f, e := os.Open(cfg.PoolMountPath())
	must(t, e)
	defer f.Close()
	mount, e := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", f.Fd()))
	must(t, e)
	var mid string
	for _, line := range strings.Split(string(mount), "\n") {
		if strings.HasPrefix(line, "mnt_id:") {
			mid = strings.Fields(line)[1]
		}
	}
	// Identity does not share the simulated mount hierarchy.
	cfg.PoolsRoot = filepath.Join(dir, "pools")
	must(t, os.Mkdir(cfg.PoolsRoot, 0700))
	must(t, os.Rename(filepath.Join(dir, "pool"), cfg.PoolMountPath()))
	testutil.WriteFile(t, cfg.MountInfoPath, fmt.Sprintf("%s 1 1:1 / %s rw - ext4 pool rw\n", mid, cfg.PoolMountPath()))
	overview := federation.NewOverview(cfg.StateDir, func() health.Report { return health.Report{NodeID: &ident.NodeID} })
	s := &Service{Config: cfg, Federation: overview, NodeID: func() string { return ident.NodeID }, Write: inventory.New("http://127.0.0.1/api/v1")}
	must(t, s.Write.Unlock("fixture"))
	s.Jobs = tasks.NewService(cfg, func(context.Context) (string, error) { return "ok", nil })
	s.Jobs.Execute = s.Execute
	overview.Control = s.Peer
	cert, e := federation.NewTLS(cfg.StateDir, "")
	must(t, e)
	sock := filepath.Join(dir, "peer")
	ln, e := net.Listen("unix", sock)
	must(t, e)
	server := &http.Server{Handler: overview.PeerHandler()}
	go server.Serve(tls.NewListener(ln, cert))
	t.Cleanup(func() { server.Close() })
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Jobs.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
	return testPeer{s, ident, sock, netip.AddrPortFrom(netip.AddrFrom16([16]byte{0: 0xfd, 15: index}), 8044).String()}
}
func pair(t *testing.T, local, remote testPeer) {
	invite, e := federation.Invite(remote.s.Config.StateDir, remote.address, local.id.Fingerprint, time.Now())
	must(t, e)
	must(t, federation.Accept(local.s.Config.StateDir, remote.id.Fingerprint, invite, time.Now()))
	local.s.clientFor = func(id string) (*http.Client, string, error) {
		c, base, e := local.s.Federation.Client(id)
		if e != nil {
			return nil, "", e
		}
		c.Transport.(*http.Transport).DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", remote.socket)
		}
		return c, base, nil
	}
}
func fixture(t *testing.T, n, other testPeer, id string) {
	p := Profile{Data: filepath.Join(n.s.Config.PoolMountPath(), "guest", "rootfs"), Definition: filepath.Join(n.s.Config.PoolMountPath(), "guest", "config"), Template: filepath.Join(n.s.Config.StateDir, "templates", "template"), ID: id, Kind: "lxc", Name: "guest", Peers: []string{other.id.NodeID}, Guest: migration.Guest{Architecture: "amd64", RequiredCPU: []string{}, Memory: 100, Archive: 4096, Expanded: 4096, Network: "guestnet", MAC: "02:00:00:00:00:01", Privileged: true, Backing: "directory", Features: []string{}}}
	b, _ := json.Marshal([]Profile{p})
	must(t, os.WriteFile(filepath.Join(n.s.Config.StateDir, "profiles.json"), b, 0600))
}
func TestPeerMoveRecoveryAndAudit(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	workload := uuid.NewString()
	fixture(t, a, b, workload)
	fixture(t, b, a, workload)
	for _, n := range []testPeer{a, b} {
		must(t, os.Mkdir(n.s.ledger().Dir, 0700))
	}
	must(t, a.s.ledger().Adopt(workload))
	sourceRuns, destRuns := true, false
	var fences, exports, starts int
	a.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "source-check":
		case "quarantine":
			sourceRuns = false
			fences++
		case "export":
			exports++
			return os.WriteFile(filepath.Join(r.dir.Path(), stageKey(g)+".archive"), []byte("offline fixture"), 0600)
		default:
			return errors.New("unexpected source operation")
		}
		return nil
	}
	failFirst := true
	b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		switch op {
		case "target-check":
			*out.(*migration.Target) = migration.Target{Architecture: "amd64", CPU: []string{}, Memory: 1000, Space: 16384, Filesystem: "ext4", Pool: "pool", Mounted: true, Names: []string{}, MACs: []string{}, Networks: []string{"guestnet"}}
		case "prepare":
			data, e := os.ReadFile(filepath.Join(r.dir.Path(), stageKey(g)+".incoming"))
			if e != nil || string(data) != "offline fixture" || sourceRuns || destRuns {
				return errors.New("bad stopped import")
			}
		case "activate":
			if failFirst {
				failFirst = false
				return errors.New("injected lost activation")
			}
			if !b.s.ledger().MayStart(workload) || a.s.ledger().MayStart(workload) || sourceRuns {
				return errors.New("unsafe ownership")
			}
			destRuns = true
			starts++
		default:
			return errors.New("unexpected destination operation")
		}
		return nil
	}
	q := Command{Node: a.id.NodeID, Operation: "move", Workload: workload, Destination: b.id.NodeID, Key: uuid.NewString()}
	run := func(want string) tasks.Detail {
		t.Helper()
		var task tasks.Task
		deadline := time.Now().Add(5 * time.Second)
		for {
			e := b.s.rpc(context.Background(), a.id.NodeID, "command", q, &task)
			if e == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal(e)
			}
			time.Sleep(10 * time.Millisecond)
		}
		var d tasks.Detail
		for time.Now().Before(deadline) {
			must(t, b.s.rpc(context.Background(), a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "detail", Name: task.ID}, &d))
			if d.State == want {
				if d.Actor != b.id.NodeID {
					t.Fatal("lost peer attribution")
				}
				return d
			}
			if d.State == "failed" && want != "failed" {
				t.Fatal(d.Events)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out", d)
		return d
	}
	d := run("failed")
	if !strings.Contains(d.Events[len(d.Events)-1].Detail, "injected") || a.s.ledger().MayStart(workload) || destRuns {
		t.Fatal(d)
	}
	q.Key = uuid.NewString()
	run("succeeded")
	if sourceRuns || !destRuns || fences != 1 || exports != 1 || starts != 1 {
		t.Fatal("retry repeated cutover")
	}
	must(t, federation.Revoke(a.s.Config.StateDir, b.id.Fingerprint))
	var res any
	if e := b.s.rpc(context.Background(), a.id.NodeID, "command", q, &res); e == nil {
		t.Fatal("revoked peer retained access")
	}
}
func TestBrowserProof(t *testing.T) {
	s := &Service{}
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, e)
	public := base64.RawURLEncoding.EncodeToString(elliptic.Marshal(key.Curve, key.X, key.Y))
	req := httptest.NewRequest("POST", "/", nil)
	req.SetPathValue("key", public)
	w := httptest.NewRecorder()
	s.Approve(w, req)
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	// A signed document with invalid fields reaches typed input validation. An
	// altered document or an expired session is rejected before dispatch.
	msg := []byte(`{"unknown":true}`)
	h := sha256.Sum256(msg)
	r, v, e := ecdsa.Sign(rand.Reader, key, h[:])
	must(t, e)
	sig := append(r.FillBytes(make([]byte, 32)), v.FillBytes(make([]byte, 32))...)
	call := func(message []byte) int {
		b, _ := json.Marshal(map[string]string{"message": base64.RawURLEncoding.EncodeToString(message), "signature": base64.RawURLEncoding.EncodeToString(sig)})
		w := httptest.NewRecorder()
		s.Browser(w, httptest.NewRequest("POST", "/", bytes.NewReader(b)))
		io.Copy(io.Discard, w.Result().Body)
		return w.Code
	}
	if call(msg) != 409 || call([]byte("{}")) != 403 {
		t.Fatal("signature validation failed")
	}
	s.browser.until = time.Now().Add(-time.Second)
	if call(msg) != 403 {
		t.Fatal("expired key accepted")
	}
}

func TestRemoteMOSOperationsAndEvacuation(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	pair(t, a, b)
	pair(t, b, a)
	socket := filepath.Join(testutil.TempDir(t), "mos")
	ln, e := net.Listen("unix", socket)
	must(t, e)
	var mu sync.Mutex
	running := false
	writes := 0
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == "POST" {
			if r.Header.Get("Authorization") != "Bearer fixture-write" || r.URL.Path != "/api/v1/lxc/containers/guest/start" {
				http.Error(w, "refused", 403)
				return
			}
			running = true
			writes++
			w.WriteHeader(204)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-read" {
			http.Error(w, "refused", 403)
			return
		}
		if r.URL.Path == "/api/v1/lxc/containers" {
			state := "stopped"
			if running {
				state = "running"
			}
			json.NewEncoder(w).Encode([]map[string]string{{"name": "guest", "state": state}})
			return
		}
		io.WriteString(w, "[]")
	})}
	go server.Serve(ln)
	t.Cleanup(func() { server.Close() })
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	read := inventory.WithTransport("http://127.0.0.1/api/v1", transport)
	must(t, read.Unlock("fixture-read"))
	writer := inventory.WithTransport("http://127.0.0.1/api/v1", transport)
	must(t, writer.Unlock("fixture-write"))
	a.s.Write = writer
	a.s.Federation.Inventory = read
	run := func(q Command, state string) tasks.Detail {
		q.Node = a.id.NodeID
		q.Key = uuid.NewString()
		var job tasks.Task
		end := time.Now().Add(4 * time.Second)
		for {
			err := b.s.rpc(context.Background(), a.id.NodeID, "command", q, &job)
			if err == nil {
				break
			}
			if time.Now().After(end) {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		var d tasks.Detail
		for time.Now().Before(end) {
			must(t, b.s.rpc(context.Background(), a.id.NodeID, "command", Command{Node: a.id.NodeID, Operation: "detail", Name: job.ID}, &d))
			if d.State == state {
				return d
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal(d)
		return d
	}
	run(Command{Operation: "start", Kind: "lxc", Name: "guest"}, "succeeded")
	report := run(Command{Operation: "evacuate", Destination: b.id.NodeID}, "succeeded")
	raw, _ := json.Marshal(report.Events)
	if !strings.Contains(string(raw), "guest skipped") {
		t.Fatal(report)
	}
	run(Command{Operation: "restart", Kind: "lxc", Name: "guest"}, "failed")
	on, err := a.s.maintenance()
	if !on || err != nil {
		t.Fatal("maintenance not recorded", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if writes != 1 {
		t.Fatal("unexpected MOS writes", writes)
	}
}
