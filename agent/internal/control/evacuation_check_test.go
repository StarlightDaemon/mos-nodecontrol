package control

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/google/uuid"
)

// The first transfer completes. Only then does the second workload or
// its placement change, while the original batch is still executing.
func TestEvacuationChangesBetweenMoves(t *testing.T) {
	for _, kind := range []string{"state", "source profile", "destination profile", "source link", "destination link", "source access", "destination access", "less room", "still fits"} {
		t.Run(kind, func(t *testing.T) {
			a, b, first, second, fences := evacuationPair(t)
			var after atomic.Bool
			var activated atomic.Int32
			a.s.lxcState = func(_ context.Context, name string) (string, error) {
				if kind == "state" && name == "second" && after.Load() {
					return "STOPPED", nil
				}
				return "RUNNING", nil
			}
			b.s.native = func(_ runtimeAdapter, op string, g migration.Grant, out any) error {
				switch op {
				case "target-check":
					available := uint64(256)
					if after.Load() {
						available = 128
						if kind == "less room" {
							available = 40
						}
					}
					*out.(*migration.Target) = migration.Target{Architecture: "amd64", CPU: []string{}, Memory: available, Space: 1 << 20, Filesystem: "ext4", Pool: "pool", Mounted: true, Names: []string{}, MACs: []string{}, Networks: []string{"guestnet"}}
				case "prepare":
				case "activate":
					activated.Add(1)
				default:
					return errors.New("unexpected destination call")
				}
				return nil
			}
			var notes []string
			change := func(_ int, msg string) error {
				notes = append(notes, msg)
				if !strings.Contains(msg, "destination confirmed the transfer") || after.Swap(true) {
					return nil
				}
				if !b.s.ledger().MayStart(first) || a.s.ledger().MayStart(first) {
					t.Fatal("first workload was not handed over")
				}
				n := a
				if strings.HasPrefix(kind, "destination") {
					n = b
				}
				switch kind {
				case "source profile", "destination profile":
					ps, err := n.s.profiles()
					if err != nil || len(ps) != 2 || ps[1].ID != second {
						t.Fatal("fixture profiles")
					}
					// The new figures still fit. Fresh placement alone would pass.
					if kind == "source profile" {
						ps[1].Guest.Memory--
					} else {
						ps[1].Guest.Memory++
					}
					return n.s.saveProfiles(ps)
				case "source link", "destination link":
					return os.WriteFile(filepath.Join(n.s.plan.net, "guestnet", "address"), []byte("02:00:00:00:00:09\n"), 0600)
				case "source access", "destination access":
					other := b
					if kind == "destination access" {
						other = a
					}
					prior, err := federation.AccessFor(n.s.Config.StateDir, other.id.NodeID)
					must(t, err)
					allowLink(t, n, other, federation.Permissions{})
					allowLink(t, n, other, prior.Allow)
				}
				return nil
			}
			q := Command{Operation: "evacuate", Node: a.id.NodeID, Destination: b.id.NodeID}
			err := a.s.evacuate(t.Context(), q, uuid.NewString(), change)
			if !after.Load() || fences[first] != 1 || a.s.ledger().MayStart(first) || !b.s.ledger().MayStart(first) {
				t.Fatal("first owner lost", err)
			}
			if kind == "still fits" {
				if err != nil || fences[second] != 1 || activated.Load() != 2 || a.s.ledger().MayStart(second) || !b.s.ledger().MayStart(second) {
					t.Fatal("ordinary capacity fluctuation blocked the second move", err)
				}
				return
			}
			if err == nil || fences[second] != 0 || activated.Load() != 1 || !a.s.ledger().MayStart(second) || b.s.ledger().MayStart(second) {
				t.Fatal("drift moved the second workload", err)
			}
			if kind == "state" && !errors.Is(err, errRunStateChanged) || kind != "state" && kind != "less room" && !errors.Is(err, errBatchChanged) {
				t.Fatal("wrong refusal", err)
			}
			if !strings.Contains(err.Error(), "second") || !strings.Contains(err.Error(), "evacuation stopped here") {
				t.Fatal("no actionable result")
			}
			text := strings.Join(notes, " ") + err.Error()
			for _, private := range []string{"evacuation_revision", "02:00:00:00:00:09", a.s.Config.PoolsRoot, b.s.Config.PoolsRoot} {
				if strings.Contains(text, private) {
					t.Fatal("private placement detail in task")
				}
			}
		})
	}
}

func TestEvacuationCapacityPreservesOlderReaders(t *testing.T) {
	v := evacuationCapacity{PlacementCapacity: migration.PlacementCapacity{Name: "guest", Memory: 100, Space: 1234}, Revision: strings.Repeat("b", 64)}
	raw, err := json.Marshal(v)
	must(t, err)
	var old migration.PlacementCapacity
	if json.Unmarshal(raw, &old) != nil || old != v.PlacementCapacity {
		t.Fatal("older readers lost placement details")
	}
	proof, err := v.placement()
	must(t, err)
	v.Memory--
	v.Space--
	if again, err := v.placement(); err != nil || again != proof {
		t.Fatal("fluctuating capacity became identity")
	}
	v.Name = "different"
	if again, err := v.placement(); err != nil || again == proof {
		t.Fatal("different destination name accepted")
	}
	for _, bad := range []string{"", "short", strings.Repeat("0", 64), strings.Repeat("z", 64)} {
		v.Revision = bad
		if got, err := v.placement(); !errors.Is(err, errBatchVersion) || got != "" {
			t.Fatal("missing or invalid placement revision accepted")
		}
	}
}

func TestEvacuationChangesDuringPreflight(t *testing.T) {
	for _, kind := range []string{"backup", "stopped", "transaction", "source network", "destination network", "unchanged"} {
		t.Run(kind, func(t *testing.T) {
			a, b, c, q := networkPeers(t)
			ctx := t.Context()
			progress := func(int, string) error { return nil }
			q.Operation, q.Memory, q.Archive, q.Expanded = "prepare-lxc", 256, 1024, 2048
			must(t, a.s.prepareLXC(ctx, q, progress))
			workload := sourceWorkload(a.id.NodeID, "guest")
			set := backupFixture(t, a)
			txn := uuid.NewString()
			var check evacuationCheck
			var changed atomic.Bool
			if kind == "stopped" {
				a.s.lxcState = func(context.Context, string) (string, error) {
					if changed.Load() {
						return "RUNNING", nil
					}
					return "STOPPED", nil
				}
			}
			msg, err := a.s.previewPlacement(ctx, Command{Workload: workload, Destination: q.Destination}, txn, &migration.Reservations{}, &check)
			must(t, err)
			if check.grant.KeepStopped != (kind == "stopped") || !strings.Contains(msg, "MOS lists 1 external backup") || strings.Contains(msg, "private-project") {
				t.Fatal("missing evacuation state or unsafe backup advice", msg)
			}
			native := b.s.native
			b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
				err := native(r, op, g, out)
				if err != nil || op != "target-check" || changed.Swap(true) {
					return err
				}
				switch kind {
				case "source network":
					return os.WriteFile(filepath.Join(a.s.plan.net, "eth10/carrier"), []byte("0"), 0600)
				case "destination network":
					return os.WriteFile(filepath.Join(b.s.plan.net, "eth20/carrier"), []byte("0"), 0600)
				case "backup":
					set(strings.Replace(backupReply, "178234", "178235", 1))
				}
				return nil
			}
			if kind == "transaction" {
				txn = uuid.NewString()
			}
			err = a.s.moveFor(ctx, workload, q.Destination, txn, moveExpectation{batch: &check}, progress)
			if changed.Load() != (kind != "transaction") {
				t.Fatal("unexpected placement request", err)
			}
			if kind == "unchanged" {
				must(t, err)
				onlyOwner(t, workload, b, a, b, c)
				checkNetwork(t, b, "br9")
				return
			}
			if err == nil || kind == "stopped" && !errors.Is(err, errRunStateChanged) || kind == "backup" && !errors.Is(err, errBackupsChanged) || kind == "transaction" && !errors.Is(err, errBatchChanged) {
				t.Fatal("wrong preflight result", err)
			}
			onlyOwner(t, workload, a, a, b, c)
			checkNetwork(t, a, "br0")
		})
	}
}

func TestEvacuationComposeReview(t *testing.T) {
	for _, kind := range []string{"edited", "layout", "stopped", "unchanged"} {
		t.Run(kind, func(t *testing.T) {
			a, b, c := composeHosts(t)
			operatorProject(t, a, "")
			_, err := automaticCompose(t, a, b, "")
			must(t, err)
			workload := composeID(a.id.NodeID, "app")
			composeOwner(t, workload, b, a, b, c)
			ctx := t.Context()
			txn := uuid.NewString()
			var check evacuationCheck
			_, err = b.s.previewPlacement(ctx, Command{Workload: workload, Destination: a.id.NodeID}, txn, &migration.Reservations{}, &check)
			must(t, err)
			var changed atomic.Bool
			native := a.s.native
			a.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
				err := native(r, op, g, out)
				if op == "target-check" && err == nil {
					changed.Store(true)
				}
				return err
			}
			// Isolate the MOS read and layout probes. Keep the native source
			// check successful to exercise the check immediately before fencing.
			digest, _, err := b.s.stackDigest(ctx, "app")
			must(t, err)
			b.s.plan.digest = func(context.Context, string) (string, bool, error) {
				if changed.Load() {
					if kind == "edited" {
						return strings.Repeat("b", 64), true, nil
					}
					if kind == "stopped" {
						return digest, false, nil
					}
				}
				return digest, true, nil
			}
			local := b.s.native
			b.s.native = func(r runtimeAdapter, op string, g migration.Grant, out any) error {
				err := local(r, op, g, out)
				if op == "layout" && kind == "layout" && changed.Load() && err == nil {
					*out.(*string) = strings.Repeat("d", 64)
				}
				return err
			}
			err = b.s.moveFor(ctx, workload, a.id.NodeID, txn, moveExpectation{batch: &check}, func(int, string) error { return nil })
			if !changed.Load() {
				t.Fatal("never reached destination", err)
			}
			if kind == "unchanged" {
				must(t, err)
				composeOwner(t, workload, a, a, b, c)
				return
			}
			if !errors.Is(err, errBatchChanged) {
				t.Fatal("changed Compose source accepted", err)
			}
			composeOwner(t, workload, b, a, b, c)
		})
	}
}

func TestEvacuationSignedCapacityFields(t *testing.T) {
	proof := strings.Repeat("a", 64)
	payload := `{"name":"guest","available_memory_bytes":1000,"available_pool_bytes":2000,"evacuation_revision":"` + proof + `"}`
	var got evacuationCapacity
	must(t, decodeEvacuationCapacity([]byte(payload), &got))
	if got.Memory != 1000 || got.Space != 2000 || got.Revision != proof || got.Name != "guest" {
		t.Fatal("lost placement fields")
	}
	for _, raw := range []string{payload + `{}`, `null`, `[]`, `{`, strings.Replace(payload, `"name"`, `"NAME":"other","name"`, 1), strings.Replace(payload, `"name"`, `"unknown":true,"name"`, 1), strings.Replace(payload, `1000`, `-1`, 1)} {
		before := got
		if !errors.Is(decodeEvacuationCapacity([]byte(raw), &got), errBatchVersion) || got != before {
			t.Fatal("ambiguous reply accepted")
		}
	}
	must(t, decodeEvacuationCapacity([]byte(`{"name":"guest","available_memory_bytes":1000,"available_pool_bytes":2000}`), &got))
	if _, err := got.placement(); !errors.Is(err, errBatchVersion) {
		t.Fatal("older reply reused previous revision")
	}
}

func TestEvacuationProfileChangesDuringInventory(t *testing.T) {
	a, b, first, second, fences := evacuationPair(t)
	b.s.native = func(_ runtimeAdapter, op string, _ migration.Grant, out any) error {
		if op != "target-check" {
			return errors.New("unexpected operation")
		}
		*out.(*migration.Target) = migration.Target{Architecture: "amd64", CPU: []string{}, Memory: 256, Space: 1 << 20, Filesystem: "ext4", Pool: "pool", Mounted: true, Names: []string{}, MACs: []string{}, Networks: []string{"guestnet"}}
		return nil
	}
	changed, blocked := false, false
	q := Command{Operation: "evacuate", Node: a.id.NodeID, Destination: b.id.NodeID}
	err := a.s.evacuate(t.Context(), q, uuid.NewString(), func(percent int, msg string) error {
		if !changed && percent == 10 {
			changed = true
			ps, e := a.s.profiles()
			must(t, e)
			ps[0].Guest.Memory--
			return a.s.saveProfiles(ps)
		}
		blocked = blocked || strings.Contains(msg, errBatchChanged.Error())
		return nil
	})
	on, e := a.s.maintenance()
	must(t, e)
	if err == nil || !changed || !blocked || on || len(fences) != 0 || !a.s.ledger().MayStart(first) || !a.s.ledger().MayStart(second) {
		t.Fatal("changed inventory reached maintenance", err)
	}
}
