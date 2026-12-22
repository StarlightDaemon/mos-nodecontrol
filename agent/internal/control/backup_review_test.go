package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/inventory"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

const backupReply = `[{"filename":"private-project.tar.xz","created":"2026-10-12T00:00:00Z","size":178234}]`

func backupFixture(t *testing.T, n testPeer) func(string) {
	t.Helper()
	var reply atomic.Value
	set := func(v string) { reply.Store(v) }
	set(backupReply)
	n.s.Write = inventory.WithTransport("http://127.0.0.1/api/v1", browserMOS(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.RequestURI() != "/api/v1/lxc/containers/guest/backups" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Errorf("unexpected MOS call %s %s", r.Method, r.URL.Path)
			return nil, errors.New("unexpected request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply.Load().(string)))}, nil
	}))
	must(t, n.s.Write.Unlock("fixture"))
	return set
}

func TestLXCBackupReview(t *testing.T) {
	for _, what := range []string{"added", "removed", "substituted", "unavailable", "recovered", "stable", "unknown"} {
		t.Run(what, func(t *testing.T) {
			a, _, q := reviewPeers(t)
			set := backupFixture(t, a)
			if what == "added" {
				set("[]")
			}
			if what == "recovered" || what == "unknown" {
				set("null")
			}
			plan, err := runReviewTask(t, a, "admin", q)
			must(t, err)
			if !plan.Ready {
				t.Fatal("backup observation blocked plan")
			}
			raw, err := json.Marshal(plan)
			must(t, err)
			for _, word := range []string{"private-project", "2026-10-12", "178234", "revision"} {
				if strings.Contains(string(raw), word) {
					t.Fatal("backup details in public plan")
				}
			}
			switch what {
			case "added":
				if plan.ListedBackups == nil || *plan.ListedBackups != 0 {
					t.Fatal("empty list")
				}
			case "recovered", "unknown":
				if plan.ListedBackups != nil {
					t.Fatal("unavailable list treated as a count")
				}
			default:
				if plan.ListedBackups == nil || *plan.ListedBackups != 1 {
					t.Fatal("missing count")
				}
			}
			move := confirmReview(t, a, "admin", q)
			switch what {
			case "added", "recovered":
				set(backupReply)
			case "removed":
				set("[]")
			case "substituted":
				set(strings.Replace(backupReply, "project", "replacement", 1))
			case "unavailable":
				set("null")
			}
			_, err = runReviewTask(t, a, "admin", move)
			if what == "stable" || what == "unknown" {
				if !errors.Is(err, errPrepared) {
					t.Fatal("unchanged advisory listing", err)
				}
			} else if !errors.Is(err, errBackupsChanged) {
				t.Fatal("stale review reached preparation", err)
			}
		})
	}
}

func TestBackupChangeAtPreflight(t *testing.T) {
	a, b, _ := againHosts(t)
	set := backupFixture(t, a)
	ctx := t.Context()
	q := Command{Node: a.id.NodeID, Operation: "prepare-lxc", Kind: "lxc", Name: "guest", Destination: b.id.NodeID, Memory: 256, Archive: 1024, Expanded: 2048}
	must(t, a.s.prepareLXC(ctx, q, func(int, string) error { return nil }))
	workload, err := a.s.placementID("lxc", "guest", sourceWorkload(a.id.NodeID, "guest"))
	must(t, err)
	for _, reserve := range []*migration.Reservations{nil, {}} {
		msg, err := a.s.preview(ctx, Command{Node: q.Node, Operation: "preview", Workload: workload, Destination: q.Destination}, uuid.NewString(), reserve)
		must(t, err)
		if !strings.Contains(msg, "MOS lists 1 external backup") || !strings.Contains(msg, "second copy") || strings.Contains(msg, "private-project") {
			t.Fatal("missing or unsafe advisory", msg)
		}
	}
	review := &planProof{backups: a.s.Write.LXCBackups(ctx, "guest")}
	native := b.s.native
	var changed atomic.Bool
	b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
		err := native(r, op, g, out)
		if op == "target-check" && err == nil {
			set(strings.Replace(backupReply, "178234", "178235", 1))
			changed.Store(true)
		}
		return err
	}
	err = a.s.moveFor(ctx, workload, q.Destination, uuid.NewString(), moveExpectation{review: review, state: "running"}, func(int, string) error { return nil })
	if !changed.Load() || !errors.Is(err, errBackupsChanged) {
		t.Fatal("changed list accepted", err)
	}
	onlyOwner(t, workload, a, a, b)
}

func TestBackupAdviceNeverClaimsCompleteness(t *testing.T) {
	a, _, _ := reviewPeers(t)
	set := backupFixture(t, a)
	for response, expected := range map[string]string{"[]": "empty list", "null": "unavailable", backupReply: "1 external backup"} {
		set(response)
		got := backupAdvice(a.s.Write.LXCBackups(context.Background(), "guest"))
		if !strings.Contains(got, expected) || !strings.Contains(got, "other backup locations") || !strings.Contains(got, "second copy") {
			t.Fatal(got)
		}
	}
}
