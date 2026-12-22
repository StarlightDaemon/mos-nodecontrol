package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

// Model separate ext4 mounts with real pinned directories and a synthetic
// mount table. Device UUIDs stay on the simulated host.
type poolFixture struct {
	root, base, volume string
}

func secondPool(t *testing.T, n testPeer, name string) *poolFixture {
	t.Helper()
	cfg := n.s.Config
	f := &poolFixture{root: filepath.Join(cfg.PoolsRoot, name), volume: uuid.NewString()}
	f.base = filepath.Join(f.root, "lxc")
	must(t, os.MkdirAll(f.base, 0700))
	raw, err := os.ReadFile(cfg.MountInfoPath)
	must(t, err)
	line := strings.Replace(string(raw), cfg.PoolMountPath(), f.root, 1)
	line = strings.Replace(line, " 1:1 ", " 3:2 ", 1)
	testutil.WriteFile(t, cfg.MountInfoPath, string(raw)+line)
	return f
}

func (f *poolFixture) host(t *testing.T, n testPeer, owner bool) {
	t.Helper()
	var items []string
	if owner {
		items = []string{"guest"}
		testutil.WriteFile(t, filepath.Join(f.base, "guest", "config"), measuredGuest)
		must(t, os.MkdirAll(filepath.Join(f.base, "guest", "rootfs"), 0700))
	}
	planHost(t, n, "4000000", map[string]string{"br0": "02:00:00:00:00:b1"}, nil, items)
	if owner {
		usesMemory(t, n, 16)
	}
	source := n.s.plan.native
	n.s.plan.native = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "lxc-config" {
			return f.base, nil
		}
		return source(ctx, args...)
	}
	n.s.plan.volumeID = func(device string) string {
		if device == "3:2" {
			return f.volume
		}
		return ""
	}
}

func approvePool(t *testing.T, n testPeer, name string) {
	t.Helper()
	desk, records := adminDesk(t, n)
	approvePoolAs(t, desk, records, name)
}

func approvePoolAs(t *testing.T, desk func(desktopRequest) *httptest.ResponseRecorder, records *[]string, name string) {
	t.Helper()
	before := len(recorded(records))
	read := desk(desktopRequest{Action: "lxc-pool-check"})
	var v poolView
	if read.Code != 200 || json.Unmarshal(read.Body.Bytes(), &v) != nil || v.Review == nil || v.Candidate != name || v.Plugin != "pool" {
		t.Fatalf("no pool proposal: %+v", v)
	}
	r := desktopRequest{Action: chooseStorage, Storage: &poolApproval{Name: name, Review: v.Review.ID, Confirm: true}}
	if w := desk(r); w.Code != 200 {
		t.Fatal("approval refused", w.Body.String())
	}
	if w := desk(r); w.Code != 409 {
		t.Fatal("approval replayed")
	}
	after := recorded(records)
	if len(after) != before+1 || !strings.Contains(after[before], "storage-mapping") || strings.Contains(after[before], name) {
		t.Fatal("storage approval audit")
	}
}

func TestPoolApprovalChecksCurrentAdministratorAndStorage(t *testing.T) {
	n := newPeer(t, 1)
	f := secondPool(t, n, "containers-a")
	f.host(t, n, true)
	desk, records := adminDesk(t, n)
	if w := callDesk(t, n.s, encryptRequest(t, n.s, desktopRequest{Action: "lxc-pool-check"})); w.Code != 403 {
		t.Fatal("unauthenticated storage inventory")
	}
	read := func() poolView {
		t.Helper()
		w := desk(desktopRequest{Action: "lxc-pool-check"})
		var v poolView
		if (f.volume != "" && strings.Contains(w.Body.String(), f.volume)) || strings.Contains(w.Body.String(), f.root) {
			t.Fatal("storage identity leaked")
		}
		if w.Code != 200 {
			t.Fatalf("expected a local pool report, got HTTP %d", w.Code)
		}
		must(t, json.Unmarshal(w.Body.Bytes(), &v))
		return v
	}
	v := read()
	if v.Current != "pool" || v.Candidate != "containers-a" || v.Review == nil || v.Available == 0 || v.Blocked != "" {
		t.Fatal(v)
	}
	if _, err := os.Lstat(filepath.Join(f.root, ".mos-nodecontrol")); !os.IsNotExist(err) {
		t.Fatal("pool inspection created a folder")
	}
	req := desktopRequest{Action: chooseStorage, Storage: &poolApproval{Name: v.Candidate, Review: v.Review.ID}}
	if w := desk(req); w.Code != 409 {
		t.Fatal("unchecked proposal applied")
	}
	req.Storage.Confirm = true
	f.volume = uuid.NewString()
	if w := desk(req); w.Code != 409 {
		t.Fatal("replaced pool approved")
	}
	req.Storage.Review = read().Review.ID
	req.Storage.Name = "../pool"
	if w := desk(req); w.Code != 409 {
		t.Fatal("caller selected a path")
	}
	if pin, err := n.s.localPin("lxc"); pin != nil || err != nil {
		t.Fatal("refusal wrote a pin")
	}
	f.volume = ""
	if v := read(); v.Blocked == "" || v.Review != nil {
		t.Fatal("missing identity approved")
	}
	f.volume = uuid.NewString()
	approvePoolAs(t, desk, records, "containers-a")
	if n.s.Config.LogPool != "pool" {
		t.Fatal("plugin pool changed")
	}
	if pin, err := n.s.localPin("compose"); err != nil || pin != nil {
		t.Fatal("LXC setting applied to Compose")
	}
	if v := read(); v.Review != nil || !v.Verified {
		t.Fatal("confirmation not observed", v)
	}
	file := filepath.Join(n.s.Config.StateDir, storageFile)
	raw, err := os.ReadFile(file)
	must(t, err)
	if strings.Contains(string(raw), f.volume) || strings.Contains(string(raw), f.root) {
		t.Fatal("raw identifiers persisted")
	}
	must(t, os.Chmod(file, 0644))
	if _, err := n.s.localPin("lxc"); !errors.Is(err, errStorageApproval) {
		t.Fatal("unsafe permissions allowed")
	}
}

func TestPoolRoundTripAcrossIndependentStorage(t *testing.T) {
	a, b, c := againHosts(t)
	first, second := secondPool(t, a, "storage-a"), secondPool(t, b, "storage-b")
	first.host(t, a, true)
	second.host(t, b, false)
	q := Command{Kind: "lxc", Operation: "plan", Name: "guest", Node: a.id.NodeID, Destination: b.id.NodeID, RequestedBy: "admin"}
	if p, err := a.s.makePlan(context.Background(), q); err != nil || p.Ready || p.Blocked == "" {
		t.Fatal("unapproved storage in source plan", err)
	}
	approvePool(t, a, "storage-a")
	if p, err := a.s.makePlan(context.Background(), q); err != nil || p.Ready || !checkFailed(p, "The native LXC folder is on the approved destination pool") {
		t.Fatal("unapproved destination pool", err)
	}
	approvePool(t, b, "storage-b")
	uid := sourceWorkload(a.id.NodeID, "guest")
	for _, step := range []struct {
		from, to testPeer
		src, dst *poolFixture
	}{{a, b, first, second}, {b, a, second, first}} {
		q.Node, q.Destination = step.from.id.NodeID, step.to.id.NodeID
		plan, err := runReviewTask(t, step.from, "admin", q)
		must(t, err)
		if plan.SourcePool != filepath.Base(step.src.root) || plan.DestinationPool != filepath.Base(step.dst.root) || !plan.Ready || plan.ReviewID == "" {
			t.Fatalf("wrong storage plan %s %s ready=%v blocked=%s checks=%+v", plan.SourcePool, plan.DestinationPool, plan.Ready, plan.Blocked, plan.Checks)
		}
		proof, _ := json.Marshal(plan)
		if strings.Contains(string(proof), step.src.volume) || strings.Contains(string(proof), step.dst.volume) {
			t.Fatal("raw identifier in plan")
		}
		move := q
		move.Operation, move.ReviewID, move.Memory, move.Archive, move.Expanded = "auto-move", plan.ReviewID, *plan.MemoryMiB, *plan.ArchiveMiB, *plan.ExpandedMiB
		_, err = runReviewTask(t, step.from, "admin", move)
		must(t, err)
		onlyOwner(t, uid, step.to, a, b, c)
		for _, n := range []testPeer{step.from, step.to} {
			p := savedGuest(t, n)
			if p.Storage == nil || !inside(p.Data, n.s.storagePath(p.Storage)) || !inside(p.Template, n.s.Config.StateDir) {
				t.Fatal("unbound profile")
			}
			if _, err = os.Stat(filepath.Join(n.s.storagePath(p.Storage), ".mos-nodecontrol", "transfers")); err != nil {
				t.Fatal("missing approved staging", err)
			}
			if _, err = os.Stat(filepath.Join(n.s.Config.PoolMountPath(), ".mos-nodecontrol", "transfers")); !os.IsNotExist(err) {
				t.Fatal("staged in the plugin pool")
			}
		}
		if step.from.id.NodeID == a.id.NodeID {
			second.host(t, b, true)
			first.host(t, a, false)
		}
	}
	p := savedGuest(t, a)
	p.Data = filepath.Join(first.root, "unrelated", "guest", "rootfs")
	if err := a.s.checkStorage(context.Background(), p); !errors.Is(err, errStorageChanged) {
		t.Fatal("different base directory accepted", err)
	}
	file := filepath.Join(a.s.Config.StateDir, storageFile)
	must(t, os.Rename(file, file+".moved"))
	if _, err := a.s.localPin("lxc"); !errors.Is(err, errStorageChanged) {
		t.Fatal("missing selection silently reverted to plugin pool", err)
	}
	approvePool(t, a, "storage-a")
	first.volume = uuid.NewString()
	if _, err := a.s.adapter(context.Background(), uid, b.id.NodeID); !errors.Is(err, errStorageChanged) {
		t.Fatal("changed filesystem used for transfer", err)
	}
	onlyOwner(t, uid, a, a, b, c)
}

func TestPoolChangeInvalidatesMoveBeforePreparation(t *testing.T) {
	for _, change := range []string{"filesystem", "folder", "new approval", "linked file"} {
		t.Run(change, func(t *testing.T) {
			a, b, _ := againHosts(t)
			first, second := secondPool(t, a, "store-a"), secondPool(t, b, "store-b")
			first.host(t, a, true)
			second.host(t, b, false)
			approvePool(t, a, "store-a")
			approvePool(t, b, "store-b")
			q := Command{Kind: "lxc", Operation: "plan", Name: "guest", Node: a.id.NodeID, Destination: b.id.NodeID, RequestedBy: "admin"}
			move := confirmReview(t, a, "admin", q)
			file := filepath.Join(b.s.Config.StateDir, storageFile)
			switch change {
			case "filesystem":
				second.volume = uuid.NewString()
			case "folder":
				must(t, os.Rename(second.base, second.base+"-old"))
				must(t, os.Mkdir(second.base, 0700))
			case "new approval":
				must(t, os.Rename(file, file+".moved"))
				approvePool(t, b, "store-b")
			case "linked file":
				must(t, os.Link(file, file+".hardlink"))
			}
			if _, err := runReviewTask(t, a, "admin", move); err == nil || errors.Is(err, errPrepared) {
				t.Fatal("changed approval reached preparation", err)
			}
			for _, n := range []testPeer{a, b} {
				profiles, err := n.s.profiles()
				must(t, err)
				if len(profiles) != 0 {
					t.Fatal("storage changed after planning but a profile was created")
				}
			}
		})
	}
}

func TestLocalReviewCannotCrossActorActionOrLifetime(t *testing.T) {
	var reviews adminReviews
	now := time.Now()
	v, err := reviews.issue("person", "first", "pool", "a", now)
	must(t, err)
	if reviews.take("guest", "first", "pool", v.ID, "a", now) == nil || reviews.take("person", "first", "other", v.ID, "a", now) == nil {
		t.Fatal("authority crossed")
	}
	if reviews.take("person", "first", "pool", v.ID, "a", now.Add(reviewLifetime)) == nil {
		t.Fatal("stale review accepted")
	}
	v, err = reviews.issue("person", "first", "pool", "a", now)
	must(t, err)
	other, err := reviews.issue("person", "first", "pool", "b", now)
	must(t, err)
	if reviews.take("person", "first", "pool", v.ID, "a", now) == nil || reviews.take("person", "first", "pool", other.ID, "a", now) == nil || reviews.take("person", "first", "pool", other.ID, "b", now) == nil {
		t.Fatal("stale or changed facts accepted")
	}
}

func TestPoolApprovalCannotMoveToNewLogin(t *testing.T) {
	n := newPeer(t, 1)
	f := secondPool(t, n, "containers-a")
	f.host(t, n, true)
	first, _ := adminDesk(t, n)
	check := desktopRequest{Action: "lxc-pool-check"}
	w := first(check)
	var v poolView
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Review == nil {
		t.Fatal("missing initial review")
	}
	apply := desktopRequest{Action: chooseStorage, Storage: &poolApproval{Name: v.Candidate, Review: v.Review.ID, Confirm: true}}
	second, records := adminDesk(t, n)
	if w := first(apply); w.Code != 403 {
		t.Fatalf("superseded login returned HTTP %d", w.Code)
	}
	if w := second(apply); w.Code != 409 {
		t.Fatalf("new login reused the old review, HTTP %d", w.Code)
	}
	if pin, err := n.s.localPin("lxc"); err != nil || pin != nil || len(recorded(records)) != 0 {
		t.Fatal("unreviewed effect")
	}
	approvePoolAs(t, second, records, v.Candidate)
}
