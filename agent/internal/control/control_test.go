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
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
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
	must(t, federation.SetPairingLock(cfg.StateDir, false))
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
	// Even optional reads must stay inside the fixture.
	writer := inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("no simulated MOS response")
	}))
	s := &Service{Config: cfg, Federation: overview, NodeID: func() string { return ident.NodeID }, Write: writer}
	// The mount table above is synthetic. Never query the build host's
	// device mapper for a simulated peer.
	s.protection.check = func(_ context.Context, _, pool, _ string) mos.Protection {
		if pool == "" {
			return mos.UnknownProtection
		}
		return mos.DirectDevice
	}
	// No test peer may inspect the build host's virtual machines.
	s.vm.Platform = func() (bool, bool) { return true, true }
	s.vm.Run = func(ctx context.Context, args ...string) (string, error) {
		if s.hooks().native == nil {
			return "", errors.New("no simulated VM inventory")
		}
		return s.hooks().native(ctx, append([]string{"virsh"}, args...)...)
	}
	s.plan = &planHooks{native: func(_ context.Context, args ...string) (string, error) {
		if strings.Join(args, " ") != "virsh --readonly --connect qemu:///system list --all --name" {
			return "", fmt.Errorf("unexpected native read %q", args)
		}
		return "", nil
	}}
	must(t, s.Write.Unlock("fixture"))
	s.lxcState = func(context.Context, string) (string, error) { return "RUNNING", nil }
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
	t.Helper()
	linkSummary(t, local, remote)
	allowLink(t, local, remote, federation.Permissions{Inventory: true, Workloads: true, Maintenance: true, Deploy: true, Terminal: true})
}

func allowLink(t *testing.T, local, remote testPeer, p federation.Permissions) {
	t.Helper()
	a, err := federation.AccessFor(local.s.Config.StateDir, remote.id.NodeID)
	must(t, err)
	a.Allow = p
	must(t, federation.SetAccess(local.s.Config.StateDir, a))
}

func taskFor(t *testing.T, local testPeer, actor string, command Command) queuedCommand {
	t.Helper()
	q := queuedCommand{Command: command}
	if id(actor) {
		a, err := federation.AccessFor(local.s.Config.StateDir, actor)
		must(t, err)
		q.AccessReview = a.Review
	}
	return q
}

func linkSummary(t *testing.T, local, remote testPeer) {
	t.Helper()
	invite, e := federation.Invite(remote.s.Config.StateDir, remote.address, local.id.Fingerprint, time.Now())
	must(t, e)
	must(t, federation.Accept(local.s.Config.StateDir, remote.id.Fingerprint, invite, time.Now()))
	routePeer(local, remote)
}

// Only the transport changes. Trust and actor checks use the real registries.
func routePeer(local, remote testPeer) {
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
func TestResumeArguments(t *testing.T) {
	original, request := uuid.NewString(), uuid.NewString()
	args := []string{"control", "local", "resume-move", uuid.NewString(), uuid.NewString(), original, request}
	cmd, err := Parse(args)
	must(t, err)
	if cmd.Transaction != original || cmd.Key != request || cmd.Workload != args[3] || cmd.Destination != args[4] {
		t.Fatal(cmd)
	}
	if _, err = Parse(args[:6]); err == nil {
		t.Fatal("missing request id")
	}
	args[5] = ""
	if _, err = Parse(args); err == nil {
		t.Fatal("missing transaction")
	}
}

func TestPeerMoveRecoveryAndAudit(t *testing.T) {
	a, b := newPeer(t, 1), newPeer(t, 2)
	// A delayed activation must resume from the recorded handover even
	// when the advisory backup listing service is unavailable.
	a.s.Write = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/backups") {
			t.Error("asked for a fresh backup list during recovery")
		}
		return nil, errors.New("unavailable")
	}))
	must(t, a.s.Write.Unlock("fixture"))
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
	phase, _, grant, err := a.s.ledger().Status(workload)
	must(t, err)
	if phase != "relinquished" {
		t.Fatal("activation was acknowledged too early", phase)
	}
	stage := filepath.Join(a.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers")
	archive := filepath.Join(stage, stageKey(grant)+".archive")
	must(t, os.Rename(archive, archive+".retained"))
	q.Operation, q.Transaction, q.Key = "resume-move", uuid.NewString(), uuid.NewString()
	rejected := run("failed")
	if !strings.Contains(rejected.Events[len(rejected.Events)-1].Detail, "no longer matches") || starts != 0 {
		t.Fatal("stale resume was not refused", rejected)
	}
	q.Key, q.Transaction = uuid.NewString(), grant.Transaction
	if d := run("succeeded"); d.Transaction != grant.Transaction || d.WorkloadID != workload {
		t.Fatal("lost transfer link", d)
	}
	phase, observed, err := a.s.ledger().Observation(workload)
	must(t, err)
	if phase != "transferred" || observed != grant {
		t.Fatal("missing durable activation acknowledgement", phase, observed)
	}
	q.Key = uuid.NewString()
	run("failed") // a second Resume after completion cannot start a new move
	q.Key, q.Transaction, q.Operation = uuid.NewString(), "", "move"
	run("succeeded")
	if sourceRuns || !destRuns || fences != 1 || exports != 1 || starts != 1 {
		t.Fatal("retry repeated cutover")
	}
	// Use the actual staging directory for cleanup. A symlink in the
	// retained tree must leave its target untouched.
	must(t, os.Rename(archive+".retained", archive))
	retained := filepath.Join(stage, stageKey(grant)+".data")
	must(t, os.Mkdir(retained, 0700))
	sentinel := filepath.Join(a.s.Config.StateDir, "keep")
	must(t, os.WriteFile(sentinel, []byte("independent file"), 0600))
	must(t, os.Symlink(sentinel, filepath.Join(retained, "link")))
	must(t, os.WriteFile(filepath.Join(retained, "payload"), []byte("retained"), 0600))
	// MOS's snapshots kept with the retained data at the fence (D-086).
	snaps := filepath.Join(stage, stageKey(grant)+".snaps")
	must(t, os.MkdirAll(filepath.Join(snaps, "snap0", "rootfs"), 0700))
	must(t, os.WriteFile(filepath.Join(snaps, "snap0", "config"), []byte("lxc.rootfs.path = dir:/x\n"), 0600))
	must(t, os.Symlink(sentinel, filepath.Join(snaps, "snap0", "link")))
	cleanup := Command{Node: a.id.NodeID, Operation: "remove-retained", Key: uuid.NewString(), Workload: workload, Transaction: grant.Transaction}
	var reply tasks.Task
	if err := b.s.rpc(context.Background(), a.id.NodeID, "command", cleanup, &reply); err == nil {
		t.Fatal("accepted remote cleanup")
	}
	wrong := cleanup
	wrong.Transaction = uuid.NewString()
	if a.s.removeRetained(context.Background(), wrong) == nil {
		t.Fatal("accepted stale cleanup")
	}
	if a.s.removeRetained(context.Background(), cleanup) == nil {
		t.Fatal("missing native activation receipt accepted")
	}
	targetStage := filepath.Join(b.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers")
	must(t, os.WriteFile(filepath.Join(targetStage, stageKey(grant)+".activated"), []byte(grant.Digest), 0600))
	b.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(r *http.Request) (*http.Response, error) {
		payload := "[]"
		if r.URL.Path == "/api/v1/lxc/containers" {
			payload = `[{"name":"guest","state":"RUNNING"}]`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(payload))}, nil
	}))
	if a.s.removeRetained(context.Background(), cleanup) == nil {
		t.Fatal("locked destination inventory accepted")
	}
	must(t, b.s.Federation.Inventory.Unlock("fixture"))
	for range 2 {
		must(t, a.s.removeRetained(context.Background(), cleanup))
	}
	for _, p := range []string{retained, archive, snaps} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("retained payload still present", err)
		}
	}
	got, err := os.ReadFile(sentinel)
	if err != nil || string(got) != "independent file" {
		t.Fatal("cleanup followed retained symlink", err)
	}
	phase, _, err = a.s.ledger().Observation(workload)
	must(t, err)
	if phase != "cleaned" || a.s.ledger().MayStart(workload) || !b.s.ledger().MayStart(workload) {
		t.Fatal("cleanup changed execution authority", phase)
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
	recordA, recordB := &[]string{}, &[]string{}
	for n, record := range map[*Service]*[]string{a.s: recordA, b.s: recordB} {
		n.Audit = func(kind, actor, subject, detail string) {
			recordMu.Lock()
			*record = append(*record, kind+":"+actor+":"+subject+":"+detail)
			recordMu.Unlock()
		}
	}
	run := func(q Command, state string) tasks.Detail {
		q.Node = a.id.NodeID
		if q.Key == "" {
			q.Key = uuid.NewString()
		}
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
	start := Command{Operation: "start", Kind: "lxc", Name: "guest", Key: uuid.NewString()}
	first := run(start, "succeeded")
	retry := run(start, "succeeded")
	if first.ID != retry.ID || retry.RequestID != start.Key || retry.Actor != b.id.NodeID {
		t.Fatal("lost acknowledgement created a second job or changed its audit identity")
	}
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
	// The activity record names the asking server on the owner, once for a
	// request that was sent twice (OL-084).
	count := func(record *[]string, entry string) (n int) {
		for _, e := range recorded(record) {
			if e == entry {
				n++
			}
		}
		return n
	}
	if n := count(recordA, "command-received:peer:"+b.id.NodeID+":start lxc/guest task recorded"); n != 1 {
		t.Fatalf("the owner's record of the asked start: %d in %v", n, recorded(recordA))
	}
	if n := count(recordA, "command-received:peer:"+b.id.NodeID+":evacuate task recorded"); n != 1 {
		t.Fatalf("the owner's record of the asked evacuation: %d in %v", n, recorded(recordA))
	}
	// Asked from the other server's page, the asking server records which
	// server it asked and that the request was taken; a refused one too.
	b.s.Write = writer
	ask := func(q Command) int {
		q.Node, q.Key = a.id.NodeID, uuid.NewString()
		body, _ := json.Marshal(q)
		w := httptest.NewRecorder()
		b.s.command("browser-test", true, w, httptest.NewRequest("POST", "/control", bytes.NewReader(body)))
		return w.Code
	}
	if code := ask(Command{Operation: "maintenance-off"}); code != 200 {
		t.Fatalf("maintenance off asked from the other server's page: %d", code)
	}
	if n := count(recordB, "command-sent:administrator:"+a.id.NodeID+":maintenance-off accepted"); n != 1 {
		t.Fatalf("the asking server's record: %d in %v", n, recorded(recordB))
	}
	if n := count(recordA, "command-received:peer:"+b.id.NodeID+":maintenance-off task recorded"); n != 1 {
		t.Fatalf("the owner's record: %d in %v", n, recorded(recordA))
	}
	if code := ask(Command{Operation: "start", Kind: "lxc", Name: "../guest"}); code == 200 {
		t.Fatal("an invalid workload was taken")
	}
	refused := false
	for _, e := range recorded(recordB) {
		refused = refused || strings.HasPrefix(e, "command-sent:administrator:"+a.id.NodeID+":start refused: ")
	}
	if !refused {
		t.Fatalf("the asking server's record of a refused request: %v", recorded(recordB))
	}
	// No answer is not a refusal: the other server may have taken the
	// request, and the record must not say that it did not.
	reach := b.s.clientFor
	b.s.clientFor = func(string) (*http.Client, string, error) { return nil, "", errors.New("fixture peer offline") }
	if code := ask(Command{Operation: "maintenance-on"}); code == 200 {
		t.Fatal("a request that could not be sent was answered")
	}
	if n := count(recordB, "command-sent:administrator:"+a.id.NodeID+":maintenance-on not confirmed: fixture peer offline"); n != 1 {
		t.Fatalf("the asking server's record of an unanswered request: %d in %v", n, recorded(recordB))
	}
	// Nor is a server error on the way: a connection that broke after the
	// request went out is answered 502 by this server's own network process.
	olderServer(b, 502, "the other server could not be reached: connection reset")
	if code := ask(Command{Operation: "maintenance-on"}); code == 200 {
		t.Fatal("a server error was passed on as an answer")
	}
	b.s.clientFor = reach
	gateway := false
	for _, e := range recorded(recordB) {
		gateway = gateway || strings.HasPrefix(e, "command-sent:administrator:"+a.id.NodeID+":maintenance-on not confirmed: no answer from the other server that can be relied on")
	}
	if !gateway {
		t.Fatalf("the asking server's record of a server error on the way: %v", recorded(recordB))
	}
	for _, e := range recorded(recordB) {
		if strings.Contains(e, "maintenance-on refused") {
			t.Fatalf("an unanswered request recorded as refused: %v", e)
		}
	}
	// Reading is not recorded.
	if code := ask(Command{Operation: "status"}); code != 200 {
		t.Fatalf("status asked from the other server's page: %d", code)
	}
	for _, e := range append(recorded(recordA), recorded(recordB)...) {
		if strings.Contains(e, ":status") {
			t.Fatalf("a read was recorded: %s", e)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if writes != 1 {
		t.Fatal("unexpected MOS writes", writes)
	}
}

func TestStorageLimitsAndPeerAuthorization(t *testing.T) {
	source, target := newPeer(t, 1), newPeer(t, 2)
	pair(t, source, target)
	pair(t, target, source)
	workload := uuid.NewString()
	fixture(t, target, source, workload)
	q := Command{Operation: "increase-storage", Key: uuid.NewString(), Node: target.id.NodeID, Workload: workload, Archive: 4, Expanded: 8}
	var reply tasks.Task
	if err := source.s.rpc(context.Background(), target.id.NodeID, "command", q, &reply); err == nil {
		t.Fatal("peer changed local storage approval")
	}
	must(t, target.s.increaseStorage(context.Background(), q))
	must(t, target.s.increaseStorage(context.Background(), q))
	p, err := target.s.profile(workload, source.id.NodeID)
	must(t, err)
	if p.Guest.Archive != 4<<20 || p.Guest.Expanded != 8<<20 || p.Guest.Memory != 100 {
		t.Fatal("incorrect updated budgets", p.Guest)
	}
	q.Archive--
	if target.s.increaseStorage(context.Background(), q) == nil {
		t.Fatal("lowered approved budget")
	}
	q.Archive = 1 << 48
	if target.s.increaseStorage(context.Background(), q) == nil {
		t.Fatal("accepted overflowing budget")
	}
}

// The requester can be a third enrolled node. Recheck its identity and the
// source delegation after placement succeeds and before denying source starts.
func TestMoveAuthorizationAtFence(t *testing.T) {
	for _, reason := range []string{"lock source", "unlock source again", "remove requesting peer", "suspend remote", "revoke workload permission", "change permission twice"} {
		t.Run(reason, func(t *testing.T) {
			a, b, caller := newPeer(t, 1), newPeer(t, 2), newPeer(t, 3)
			pair(t, a, caller)
			pair(t, a, b)
			pair(t, b, a)
			workload := uuid.NewString()
			for _, endpoints := range [][2]testPeer{{a, b}, {b, a}} {
				fixture(t, endpoints[0], endpoints[1], workload)
				must(t, os.Mkdir(endpoints[0].s.ledger().Dir, 0700))
			}
			must(t, a.s.ledger().Adopt(workload))
			a.s.native = func(_ runtimeAdapter, op string, _ migration.Grant, _ any) error {
				if op != "source-check" {
					t.Errorf("unexpected source operation %s", op)
					return errors.New("unexpected source operation")
				}
				return nil
			}
			b.s.native = func(_ runtimeAdapter, op string, _ migration.Grant, out any) error {
				if op != "target-check" {
					return errors.New("unexpected destination operation")
				}
				*out.(*migration.Target) = migration.Target{Architecture: "amd64", CPU: []string{}, Memory: 1000, Space: 16384, Filesystem: "ext4", Pool: "pool", Mounted: true, Names: []string{}, MACs: []string{}, Networks: []string{"guestnet"}}
				return nil
			}
			cmd, err := json.Marshal(taskFor(t, a, caller.id.NodeID, Command{Operation: "move", Workload: workload, Destination: b.id.NodeID}))
			must(t, err)
			changed := false
			err = a.s.Execute(context.Background(), tasks.Task{ID: uuid.NewString(), Actor: caller.id.NodeID}, string(cmd), func(percent int, _ string) error {
				if percent == 25 {
					changed = true
					switch reason {
					case "lock source", "unlock source again":
						a.s.Write.Forget()
						if reason == "unlock source again" {
							must(t, a.s.Write.Unlock("fixture"))
						}
					case "suspend remote":
						return federation.SuspendRemote(a.s.Config.StateDir)
					case "revoke workload permission", "change permission twice":
						allowLink(t, a, caller, federation.Permissions{Inventory: true})
						if reason == "change permission twice" {
							allowLink(t, a, caller, federation.Permissions{Inventory: true, Workloads: true})
						}
					default:
						return federation.Revoke(a.s.Config.StateDir, caller.id.Fingerprint)
					}
				}
				return nil
			})
			if !changed || err == nil || !a.s.ledger().MayStart(workload) || b.s.ledger().MayStart(workload) {
				t.Fatal("lost authority crossed cutover", changed, err)
			}
		})
	}
}
