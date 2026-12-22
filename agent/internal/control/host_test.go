package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/hostprep"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/google/uuid"
)

// No real hardware or native change API is touched in these tests.
type mockHost struct {
	f                     hostprep.Facts
	writes, confirmations int
	lost                  bool
}

func hostFixture(t *testing.T, n testPeer) (*mockHost, hostRequest) {
	t.Helper()
	waitFor(t, func() bool { _, err := n.s.Jobs.LatestHost(t.Context()); return err == nil })
	f := hostprep.Facts{Node: n.id.NodeID, Boot: uuid.NewString(), Revision: strings.Repeat("a", 64), Complete: true, Idle: true, IndependentRecovery: true}
	f.Disk = &hostprep.Disk{Name: "vdb", WWN: "0x500000000000002a", Bytes: 4 << 30, Whole: true, Writable: true, Fixed: true, Unmounted: true, NoChildren: true, NoHolders: true,
		Unique: true, Local: true, UnusedByHost: true, PathFree: true, NameFree: true, BlankVerified: true, Disposable: true}
	h := &mockHost{f: f}
	n.s.host.survey = h
	q := hostRequest{Node: n.id.NodeID, Change: &hostprep.Request{Operation: hostprep.Create, Pool: &hostprep.Pool{Name: "guest", Disk: "vdb", RequiredMiB: 512}}}
	return h, q
}
func (m *mockHost) Options(context.Context) (hostprep.Options, error) {
	return hostprep.Options{Ports: []string{"eth2"}, Disks: []string{"vdb"}}, nil
}
func (m *mockHost) Observe(context.Context, hostprep.Request) (hostprep.Facts, error) {
	return m.f, nil
}
func (m *mockHost) ApplyHost(_ context.Context, _ hostprep.Receipt, _ hostprep.Request) error {
	m.writes++
	if m.lost {
		return errors.New("internal provider failure with private device output")
	}
	return nil
}
func (m *mockHost) InspectHost(_ context.Context, r hostprep.Receipt) (hostprep.Result, error) {
	result := hostprep.Result{ID: r.ID, Node: r.Node, Target: r.Target, Settled: true}
	if r.Operation.IsBridge() {
		result.Segment, result.Peer, result.Storage, result.Management = true, true, true, true
		result.Confirmed = m.confirmations > 0
		result.Settled = result.Confirmed
		result.RollbackArmed = !result.Confirmed
	} else {
		result.Registered, result.MountedExt4, result.Writable, result.FreeMiB = true, true, true, r.RequiredMiB
	}
	return result, nil
}
func (m *mockHost) ConfirmNetwork(_ context.Context, _ hostprep.Receipt) error {
	m.confirmations++
	return nil
}

func hostCall(t *testing.T, desk func(desktopRequest) *httptest.ResponseRecorder, action string, q hostRequest, want int) string {
	t.Helper()
	w := desk(desktopRequest{Action: action, Host: &q})
	b := w.Body.String()
	if w.Code != want || strings.Contains(b, "internal provider") || strings.Contains(b, "fixture.") {
		t.Fatalf("%s got %d, want %d", action, w.Code, want)
	}
	return b
}

func TestHostPreviewOnlyWithoutQualifiedDriver(t *testing.T) {
	n := newPeer(t, 1)
	f, q := hostFixture(t, n)
	desk, records := adminDesk(t, n)
	if w := callDesk(t, n.s, encryptRequest(t, n.s, desktopRequest{Action: "host-options", Host: &q})); w.Code != 403 {
		t.Fatal("unverified administrator")
	}
	got := hostCall(t, desk, "host-options", hostRequest{Node: q.Node}, 200)
	if strings.Contains(got, f.f.Disk.WWN) || !strings.Contains(got, `"vdb"`) {
		t.Fatal("unsafe device list")
	}
	body := hostCall(t, desk, "host-preview", q, 200)
	var plan hostPlan
	must(t, json.Unmarshal([]byte(body), &plan))
	if plan.Blocked == "" || !plan.Irreversible || plan.Review != nil || strings.Contains(body, f.f.Revision) || strings.Contains(body, f.f.Boot) {
		t.Fatal("issued unverified decision")
	}
	q.Review = uuid.NewString()
	q.Confirm = true
	hostCall(t, desk, "host-approve", q, 409)
	q.Initialize = true
	q.Identity = f.f.Disk.WWN
	hostCall(t, desk, "host-initialize", q, 409)
	if len(*records) > 0 || f.writes > 0 {
		t.Fatal("read-only path changed the host")
	}
	for _, action := range []string{"host-approve", "host-initialize", "host-preview", "host-options", "host-inspect"} {
		data, _ := json.Marshal(Command{Node: q.Node, Operation: action, Key: uuid.NewString()})
		w := httptest.NewRecorder()
		n.s.Local(w, httptest.NewRequest(http.MethodPost, "/control", bytes.NewReader(data)))
		if w.Code == 200 {
			t.Fatal("accepted as a control job", action)
		}
	}
}

func TestSeparateHostDecisions(t *testing.T) {
	n := newPeer(t, 1)
	f, request := hostFixture(t, n)
	n.s.host.driver = f
	desk, records := adminDesk(t, n)
	proposal := func(action string, q hostRequest) hostRequest {
		t.Helper()
		var plan hostPlan
		must(t, json.Unmarshal([]byte(hostCall(t, desk, action, q, 200)), &plan))
		if plan.Review == nil || !id(plan.Review.ID) || plan.Initialization != (action == "host-approve") || plan.Identity != f.f.Disk.WWN {
			t.Fatal("wrong host review")
		}
		q.Review = plan.Review.ID
		q.Confirm = true
		q.Initialize = plan.Initialization
		if q.Initialize {
			q.Identity = plan.Identity
		}
		return q
	}
	preview := func() hostRequest { return proposal("host-preview", request) }
	p := preview()
	direct := p
	direct.Initialize = true
	direct.Identity = f.f.Disk.WWN
	hostCall(t, desk, "host-initialize", direct, 409)
	p = preview()
	hostCall(t, desk, "host-cancel", hostRequest{Node: p.Node, Review: p.Review}, 200)
	hostCall(t, desk, "host-approve", p, 409)
	p = preview()
	n.s.approvals.mu.Lock()
	entry := n.s.approvals.pending[p.Review]
	entry.until = time.Now().Add(-time.Second)
	n.s.approvals.pending[p.Review] = entry
	n.s.approvals.mu.Unlock()
	hostCall(t, desk, "host-approve", p, 409)
	p = preview()
	p.Node = uuid.NewString()
	hostCall(t, desk, "host-approve", p, 409)
	p = preview()
	f.f.Boot = uuid.NewString()
	hostCall(t, desk, "host-approve", p, 409)
	p = preview()
	f.f.Disk.Disposable = false
	hostCall(t, desk, "host-approve", p, 409)
	f.f.Disk.Disposable = true
	hostCall(t, desk, "host-approve", p, 409)
	p = preview()
	second := proposal("host-approve", p)
	hostCall(t, desk, "host-approve", p, 409)
	second.Identity = "vdb"
	hostCall(t, desk, "host-initialize", second, 409)
	second.Identity = f.f.Disk.WWN
	hostCall(t, desk, "host-initialize", second, 409)
	second = proposal("host-approve", preview())
	f.f.Disk.WWN = "0x500000000000002b"
	hostCall(t, desk, "host-initialize", second, 409)
	second = proposal("host-approve", preview())
	preview()
	hostCall(t, desk, "host-initialize", second, 409)
	second = proposal("host-approve", preview())
	if f.writes != 0 {
		t.Fatal("a preview or first approval changed the host")
	}
	f.lost = true
	hostCall(t, desk, "host-initialize", second, 409)
	hostCall(t, desk, "host-initialize", second, 409)
	hostCall(t, desk, "host-preview", request, 409)
	info := hostCall(t, desk, "host-options", hostRequest{Node: request.Node}, 200)
	var options hostOptions
	must(t, json.Unmarshal([]byte(info), &options))
	if options.Latest == nil || options.Latest.State != hostprep.Inspect || strings.Contains(info, f.f.Disk.WWN) {
		t.Fatal("lost reply did not leave a private record")
	}
	got := hostCall(t, desk, "host-inspect", hostRequest{Node: request.Node, Record: options.Latest.ID}, 200)
	if !strings.Contains(got, `"verified"`) || strings.Contains(got, f.f.Disk.WWN) || f.writes != 1 || f.confirmations != 0 {
		t.Fatal("repeated or unverified format")
	}
	if len(*records) != 2 {
		t.Fatal("missing activity record", len(*records))
	}
	for _, entry := range *records {
		if !strings.Contains(entry, "host-change") || strings.Contains(entry, "vdb") || strings.Contains(entry, f.f.Disk.WWN) {
			t.Fatal("leaky audit")
		}
	}
}

func TestHostApprovalBoundToVerifiedMOSSession(t *testing.T) {
	n := newPeer(t, 1)
	f, request := hostFixture(t, n)
	n.s.host.driver = f
	allowed := make(map[string]bool)
	n.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(req *http.Request) (*http.Response, error) {
		code := 403
		if allowed[req.Header.Get("Authorization")] {
			code = 200
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}))
	desk := func(actor, session string) func(desktopRequest) *httptest.ResponseRecorder {
		claims, _ := json.Marshal(map[string]any{"id": actor, "role": "admin", "exp": time.Now().Add(time.Hour).Unix()})
		token := "fixture." + wire.EncodeToString(claims) + "." + session
		allowed["Bearer "+token] = true
		return func(req desktopRequest) *httptest.ResponseRecorder {
			req.Token = token
			return callDesk(t, n.s, encryptRequest(t, n.s, req))
		}
	}
	original := desk("owner", "first")
	for _, other := range []func(desktopRequest) *httptest.ResponseRecorder{desk("owner", "second"), desk("sibling", "third")} {
		var plan hostPlan
		must(t, json.Unmarshal([]byte(hostCall(t, original, "host-preview", request, 200)), &plan))
		step := request
		step.Confirm, step.Review = true, plan.Review.ID
		hostCall(t, other, "host-approve", step, 409)
		must(t, json.Unmarshal([]byte(hostCall(t, original, "host-preview", request, 200)), &plan))
		step.Review = plan.Review.ID
		must(t, json.Unmarshal([]byte(hostCall(t, original, "host-approve", step, 200)), &plan))
		step.Initialize, step.Identity, step.Review = true, plan.Identity, plan.Review.ID
		hostCall(t, other, "host-initialize", step, 409)
	}
	if f.writes != 0 {
		t.Fatal("review crossed a session boundary")
	}
}

func TestHostBridgeHasOwnApproval(t *testing.T) {
	for _, op := range []hostprep.Operation{hostprep.Bridge, hostprep.UntaggedBridge} {
		t.Run(string(op), func(t *testing.T) { checkBridgeApproval(t, op) })
	}
}

func checkBridgeApproval(t *testing.T, op hostprep.Operation) {
	t.Helper()
	n := newPeer(t, 1)
	f, q := hostFixture(t, n)
	n.s.host.driver = f
	desk, _ := adminDesk(t, n)
	f.f.Disk = nil
	f.f.Link = &hostprep.Link{Name: "eth2", MAC: "02:00:00:00:11:23", Index: 4, MTU: 1500, Physical: true, Up: true, Carrier: true,
		Unassigned: true, NamesFree: true, UnusedByHost: true, SwitchVerified: true, RollbackBeforeRestart: true}
	q.Change = &hostprep.Request{Operation: op, Network: &hostprep.Network{Port: "eth2", Bridge: "br4", MTU: 1500, Segment: "service"}}
	if op == hostprep.Bridge {
		q.Change.Network.VLAN = 86
	}
	preview := func() hostRequest {
		var plan hostPlan
		must(t, json.Unmarshal([]byte(hostCall(t, desk, "host-preview", q, 200)), &plan))
		if plan.Review == nil || plan.Irreversible {
			t.Fatal("unexpected decision")
		}
		a := q
		a.Review = plan.Review.ID
		a.Confirm = true
		return a
	}
	a := preview()
	other := *q.Change.Network
	if op == hostprep.Bridge {
		other.VLAN = 0
		a.Change = &hostprep.Request{Operation: hostprep.UntaggedBridge, Network: &other}
	} else {
		other.VLAN = 86
		a.Change = &hostprep.Request{Operation: hostprep.Bridge, Network: &other}
	}
	hostCall(t, desk, "host-approve", a, 409)
	if f.writes != 0 {
		t.Fatal("changed attachment kept its approval")
	}
	a = preview()
	if op == hostprep.Bridge {
		a.Change.Network.VLAN++
	} else {
		a.Change.Network.MTU--
	}
	hostCall(t, desk, "host-approve", a, 409)
	a = preview()
	n.s.runtimeMu.Lock()
	hostCall(t, desk, "host-approve", a, 409)
	n.s.runtimeMu.Unlock()
	f.f.Link.Unassigned = false
	hostCall(t, desk, "host-approve", a, 409)
	f.f.Link.Unassigned = true
	a = preview()
	hostCall(t, desk, "host-approve", a, 200)
	hostCall(t, desk, "host-approve", a, 409)
	if f.writes != 1 || f.confirmations != 1 {
		t.Fatal("expected a single application and post-check confirmation")
	}
	rec, err := n.s.Jobs.LatestHost(t.Context())
	if err != nil || rec.Operation != op || rec.State != hostprep.Applied || rec.RequiredMiB != 0 {
		t.Fatal("wrong recorded operation", err)
	}
}

func TestHostLoginLostAfterReservation(t *testing.T) {
	n := newPeer(t, 1)
	f, q := hostFixture(t, n)
	n.s.host.driver = f
	desk, _ := adminDesk(t, n)
	var v hostPlan
	must(t, json.Unmarshal([]byte(hostCall(t, desk, "host-preview", q, 200)), &v))
	q.Confirm, q.Review = true, v.Review.ID
	must(t, json.Unmarshal([]byte(hostCall(t, desk, "host-approve", q, 200)), &v))
	q.Initialize, q.Identity, q.Review = true, v.Identity, v.Review.ID
	// Simulate MOS revoking this login after the journal has durably
	// reserved the disk. No login value or request body is recorded.
	original := n.s.Federation.Inventory
	defer func() { n.s.Federation.Inventory = original }()
	rejected := 0
	n.s.Federation.Inventory = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(req *http.Request) (*http.Response, error) {
		last, err := n.s.Jobs.LatestHost(req.Context())
		if err != nil {
			return nil, err
		}
		code := 200
		if last.State == hostprep.Reviewing {
			code = 403
			rejected++
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}))
	hostCall(t, desk, "host-initialize", q, 409)
	last, err := n.s.Jobs.LatestHost(t.Context())
	if err != nil || last.State != hostprep.Cancelled || rejected != 1 || f.writes != 0 {
		t.Fatal("revoked login reached the host")
	}
	n.s.Federation.Inventory = original
	hostCall(t, desk, "host-initialize", q, 409)
	if f.writes != 0 {
		t.Fatal("refused initialization replayed")
	}
}
