package control

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

func TestProtectedComposeThreeOwners(t *testing.T) {
	a, b, c := composeHosts(t)
	for _, n := range []composeNode{a, b, c} {
		protectLXC(n.testPeer)
	}
	operatorProject(t, a, "apps/app")
	uid := composeID(a.id.NodeID, "app")
	sibling := filepath.Join(a.pool, "apps/app/other")
	must(t, writeTree(sibling, map[string]string{"kept": "outside bind"}))
	last := uint64(0)
	for _, step := range [][2]composeNode{{a, b}, {b, c}, {c, a}} {
		from, to := step[0], step[1]
		if from.s == c.s {
			original := a.s.Federation.Inventory
			desk, _ := adminDesk(t, a.testPeer)
			authorizeReturn(t, desk, uid, c.id.NodeID)
			a.s.Federation.Inventory = original
			must(t, os.WriteFile(filepath.Join(c.volume("db"), "data.txt"), []byte("updated volume"), 0600))
			must(t, os.WriteFile(filepath.Join(c.pool, "nodecontrol-apps", uid, "index.html"), []byte("updated bind"), 0600))
		}
		q := Command{Node: from.id.NodeID, Operation: "plan", Kind: "compose", Name: "app", Destination: to.id.NodeID}
		p, err := runReviewTask(t, from.testPeer, "admin", q)
		must(t, err)
		if !p.Ready || !id(p.ReviewID) {
			t.Fatal("no protected review", p.Blocked)
		}
		q.Operation, q.Memory, q.Archive, q.Expanded, q.DataRoot, q.ReviewID = "auto-move", *p.MemoryMiB, *p.ArchiveMiB, *p.ExpandedMiB, p.BindDirectory, p.ReviewID
		_, err = runReviewTask(t, from.testPeer, "admin", q)
		must(t, err)
		seen := false
		for _, check := range p.Checks {
			if check.OK && strings.Contains(check.What, "LUKS2") {
				seen = true
			}
		}
		if !seen {
			t.Fatal("missing confirmation")
		}
		epoch := composeOwner(t, uid, to, a, b, c)
		if epoch <= last {
			t.Fatal("stale owner")
		}
		last = epoch
		_, g, err := to.s.ledger().Observation(uid)
		must(t, err)
		if !g.ProtectedCompose || g.ProtectedLXC || g.KeepStopped {
			t.Fatal("lost Compose protection")
		}
		raw, err := json.Marshal(p)
		must(t, err)
		if strings.Contains(string(raw), from.pool) || strings.Contains(string(raw), to.pool) {
			t.Fatal("private path in plan")
		}
	}
	if readTree(sibling)["kept"] != "outside bind" || readTree(a.volume("db"))["data.txt"] != "updated volume" || readTree(filepath.Join(a.pool, "apps/app/www"))["index.html"] != "updated bind" {
		t.Fatal("wrong returned data")
	}
}

func TestProtectedComposeRefusalBeforeRegistration(t *testing.T) {
	for _, kind := range []string{"source unknown", "direct", "state", "volume", "after review", "before placement"} {
		t.Run(kind, func(t *testing.T) {
			a, b, _ := composeHosts(t)
			af, bf := protectLXC(a.testPeer), protectLXC(b.testPeer)
			operatorProject(t, a, "")
			q := Command{Node: a.id.NodeID, Operation: "plan", Kind: "compose", Name: "app", Destination: b.id.NodeID}
			original, err := os.ReadFile(a.mos.stackFile("app"))
			must(t, err)
			ctx := t.Context()
			switch kind {
			case "source unknown":
				af.unknown.Store(true)
			case "direct":
				bf.direct.Store(true)
			case "state":
				bf.stateDirect.Store(true)
			case "volume":
				original := a.s.plan.native
				a.s.plan.native = func(ctx context.Context, args ...string) (string, error) {
					if args[0] == "docker" && args[1] == "volume" {
						return b.volume("db"), nil
					}
					return original(ctx, args...)
				}
			case "after review":
				move := confirmReview(t, a.testPeer, "admin", q)
				af.direct.Store(true)
				if _, err = runReviewTask(t, a.testPeer, "admin", move); err == nil {
					t.Fatal("accepted stale source")
				}
				bf.direct.Store(true)
				af.direct.Store(false)
			}
			if kind != "before placement" {
				p, err := a.s.makePlan(ctx, q)
				must(t, err)
				if p.Ready || p.Blocked == "" {
					t.Fatal("unsafe plan", p.Blocked, p.Checks)
				}
			}
			q.Operation, q.Memory, q.Archive, q.Expanded = "prepare-compose", 256, 1024, 2048
			if err := a.s.prepareCompose(ctx, q, func(percent int, _ string) error {
				if kind == "before placement" && percent == 25 {
					bf.direct.Store(true)
				}
				return nil
			}); err == nil {
				t.Fatal("accepted unsafe preparation")
			}
			for _, n := range []composeNode{a, b} {
				ps, err := n.s.profiles()
				must(t, err)
				if len(ps) != 0 {
					t.Fatal("unexpected saved profile")
				}
			}
			after, err := os.ReadFile(a.mos.stackFile("app"))
			must(t, err)
			if string(after) != string(original) {
				t.Fatal("source changed")
			}
			if _, err := os.Stat(b.mos.stackFile("app")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("registered destination")
			}
		})
	}
}

func TestProtectedComposeResume(t *testing.T) {
	for _, stage := range []int{50, 85} {
		a, b, c := composeHosts(t)
		protectLXC(a.testPeer)
		target := protectLXC(b.testPeer)
		operatorProject(t, a, "")
		uid := composeID(a.id.NodeID, "app")
		q := Command{Node: a.id.NodeID, Operation: "prepare-compose", Kind: "compose", Name: "app", Destination: b.id.NodeID, Memory: 256, Archive: 1024, Expanded: 2048}
		ctx := t.Context()
		progress := func(int, string) error { return nil }
		must(t, a.s.prepareCompose(ctx, q, progress))
		txn := uuid.NewString()
		err := a.s.move(ctx, uid, q.Destination, txn, func(n int, _ string) error {
			if n == stage {
				target.direct.Store(true)
			}
			return nil
		})
		if err == nil {
			t.Fatal("lost protection")
		}
		phase, g, err := a.s.ledger().Observation(uid)
		must(t, err)
		if !g.ProtectedCompose || stage == 50 && phase != "fenced" || stage == 85 && phase != "relinquished" {
			t.Fatal("wrong recovery", phase)
		}
		resume := moveExpectation{resume: txn}
		if err := a.s.moveFor(ctx, uid, q.Destination, uuid.NewString(), resume, progress); err == nil {
			t.Fatal("unsafe resume")
		}
		for _, n := range []composeNode{a, b} {
			if n.s.ledger().MayStart(uid) {
				t.Fatal("startable before safe resume")
			}
			if _, err := os.Stat(n.permit(uid)); !os.IsNotExist(err) {
				t.Fatal("active start permit")
			}
		}
		target.direct.Store(false)
		must(t, a.s.moveFor(ctx, uid, q.Destination, uuid.NewString(), resume, progress))
		composeOwner(t, uid, b, a, b, c)
	}
}

func TestProtectedComposeWire(t *testing.T) {
	a, b, _ := composeHosts(t)
	p := composePlacement{ProtectedCompose: true, Name: "app", ID: composeID(a.id.NodeID, "app"), Memory: 256, Archive: 1024, Expanded: 2048}
	raw, err := json.Marshal(p)
	must(t, err)
	path := networkPath("compose-placement", p)
	if path != "protected-compose-placement" || !signedOnly[path] {
		t.Fatal("route")
	}
	old := "compose-placement"
	if code, _ := deliverMethod(b.testPeer, "POST", a.id.NodeID, old, raw, signAs(t, a.testPeer, b.testPeer, "POST", old, raw)); code != 409 {
		t.Fatal("old route", code)
	}
	if code, _ := deliverMethod(b.testPeer, "POST", a.id.NodeID, path, raw, ""); code == 200 {
		t.Fatal("unsigned")
	}
	if _, err := b.s.planFacts(t.Context(), a.id.NodeID, planAsk{ProtectedCompose: true, Kind: "lxc", Name: "guest", Guest: migration.Guest{Kind: "lxc", Name: "guest"}}); err == nil {
		t.Fatal("accepted LXC")
	}
	if !errors.Is(networkAnswer(planAsk{ProtectedCompose: true}, planFacts{ProtectedLXC: true}), errDestinationProtection) {
		t.Fatal("accepted unrelated acknowledgement")
	}
}

func TestProtectedComposeMissingNetwork(t *testing.T) {
	a, b, _ := composeHosts(t)
	protectLXC(a.testPeer)
	protectLXC(b.testPeer)
	operatorProject(t, a, "")
	must(t, os.Rename(filepath.Join(b.s.plan.net, "lo"), filepath.Join(b.s.plan.net, "other")))
	q := Command{Node: a.id.NodeID, Operation: "plan", Kind: "compose", Name: "app", Destination: b.id.NodeID}
	p, err := runReviewTask(t, a.testPeer, "admin", q)
	must(t, err)
	if p.Ready || p.ReviewID != "" || !checkFailed(p, "The destination confirms its local network") {
		t.Fatal("incomplete network evidence accepted")
	}
	if p.Suggestion != nil {
		for _, s := range p.Suggestion.Ranked {
			if s.Node == q.Destination {
				t.Fatal("incomplete destination recommended")
			}
		}
	}
	for _, kind := range []string{"lxc", "compose"} {
		n := uint64(512)
		checks := planChecks([]string{"private-future-reason"}, planFacts{}, MovePlan{Kind: kind, MemoryMiB: &n, ArchiveMiB: &n, ExpandedMiB: &n})
		last := checks[len(checks)-1]
		if last.OK || strings.Contains(last.Detail, "private-future-reason") || !strings.Contains(last.What, "every placement") {
			t.Fatal("unknown reason ignored or exposed", last)
		}
	}
}
