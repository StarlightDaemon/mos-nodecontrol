package vmguard

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmchannel"
	"github.com/google/uuid"
)

func TestNativePeerLocalNames(t *testing.T) {
	request := uuid.NewString()
	state, disk, err := socketPaths(nativeRoot, request)
	must(t, err)
	dir := filepath.Base(filepath.Dir(state))
	raw, err := base64.RawURLEncoding.DecodeString(dir)
	must(t, err)
	id, err := uuid.FromBytes(raw)
	must(t, err)
	if id.String() != request || state != nativeRoot+"/"+dir+"/mem" || disk != nativeRoot+"/"+dir+"/disk" {
		t.Fatal("data paths not separated")
	}
	// 72 bytes for NC_TEST_TMP plus the test's own short directory.
	_, longest, err := socketPaths("/"+strings.Repeat("x", 78), request)
	must(t, err)
	if len(longest) != 107 {
		t.Fatal("socket path limit")
	}
	for _, bad := range []string{"", "x", "../" + request, request + "/state", uuid.Nil.String()} {
		if _, _, err := socketPaths(nativeRoot, bad); err == nil {
			t.Fatal("ambiguous request")
		}
	}
	for _, base := range []string{"", "/", "relative", "/a/../b", "/" + strings.Repeat("x", 79)} {
		if _, _, err := socketPaths(base, request); err == nil {
			t.Fatal("unsafe socket root")
		}
	}
	ep := LiveEndpoint{Name: request, Approval: migration.LiveApproval{Request: request}}
	body, err := json.Marshal(ep)
	must(t, err)
	if string(body) != "{}" || strings.Contains(fmt.Sprintf("%v %#v", ep, ep), request) {
		t.Fatal("leaked guest request")
	}
}

type incomingQuery struct{ DomainReader }

func (q incomingQuery) ObserveIncomingVM(ctx context.Context, name, id string) (LocalState, error) {
	return q.ObserveVM(ctx, name, id, true)
}

func observationPlan(t *testing.T, x *observationCase) migration.LivePlan {
	t.Helper()
	a := x.b.g.Approval
	state, err := x.h.reader.ObserveVM(t.Context(), a.Name, a.UUID, true)
	must(t, err)
	d, err := state.VerifiedDefinition(a, 61002, true)
	must(t, err)
	layout, err := d.LiveLayout(a)
	must(t, err)
	return migration.LivePlan{
		Transaction: uuid.NewString(), Workload: x.b.g.Workload, Source: x.b.l.Node,
		Destination: uuid.NewString(), Epoch: 2, Review: [32]byte{1}, Layout: layout, Bytes: a.Bytes,
	}
}

func TestNativePeerMatchesBootAndPlan(t *testing.T) {
	x := newObservation(t)
	plan := observationPlan(t, x)
	check := func(p processProof) error {
		must(t, p.match(plan, true))
		if p.match(plan, false) == nil {
			t.Fatal("wrong side")
		}
		for _, change := range []func(*migration.LivePlan){
			func(p *migration.LivePlan) { p.Workload = uuid.NewString() },
			func(p *migration.LivePlan) { p.Source = uuid.NewString() },
			func(p *migration.LivePlan) { p.Layout[0]++ },
			func(p *migration.LivePlan) { p.Bytes += 512 },
			func(p *migration.LivePlan) { p.SourceEncrypted, p.DestinationEncrypted = true, true },
		} {
			altered := plan
			change(&altered)
			if p.match(altered, true) == nil {
				t.Fatal("wrong placement")
			}
		}
		bad := p
		bad.binding[0]++
		if bad.match(plan, true) == nil {
			t.Fatal("wrong invocation")
		}
		return p.recheck(t.Context())
	}
	must(t, x.h.withProcess(t.Context(), "orbit", false, check))
	if err := x.h.withProcess(t.Context(), "orbit", true, func(p processProof) error {
		t.Fatal("ordinary observation accepted as incoming")
		return nil
	}); err == nil {
		t.Fatal("missing pause evidence")
	}
	x.h.reader = incomingQuery{x.h.reader}
	plan.Source, plan.Destination = plan.Destination, plan.Source
	must(t, x.h.withProcess(t.Context(), "orbit", true, func(p processProof) error {
		return p.match(plan, false)
	}))
}

func TestNativePeerRechecksDuringOpen(t *testing.T) {
	for _, what := range []string{"valid", "valid incoming", "disk", "daemon", "definition", "process", "closed", "error", "cancelled", "wrong socket", "approval"} {
		t.Run(what, func(t *testing.T) {
			x := newObservation(t)
			changed := false
			read := x.h.reader
			x.h.reader = queryFunc(func(ctx context.Context, name, id string, running bool) (LocalState, error) {
				state, err := read.ObserveVM(ctx, name, id, running)
				if changed {
					state.Active = strings.ReplaceAll(state.Active, "131072", "262144")
				}
				return state, err
			})
			incoming := what == "valid incoming"
			if incoming {
				x.h.reader = incomingQuery{x.h.reader}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			path, err := filepath.Abs(filepath.Join(testutil.TempDir(t), "state"))
			must(t, err)
			server, client := dataSockets(t, path)
			socket := server
			if incoming {
				socket = client
			}
			must(t, x.h.withProcess(ctx, "orbit", incoming, func(p processProof) error {
				// The process and disk checks use the simulated VM fixture.
				// The socket uses the actual local test process credentials.
				child := p.peer.handle
				p.peer = nativeTestPeer(t, os.Getpid())
				var mu sync.Mutex
				if what == "wrong socket" {
					path += ".disk"
				}
				pathData := p.protect(vmchannel.DataPath{Open: func(ctx context.Context) (*net.UnixConn, error) {
					switch what {
					case "disk":
						x.b.g.Registration = Registration{}
					case "daemon":
						x.b.process.Since++
					case "definition":
						changed = true
					case "process":
						must(t, x.release.Close())
						must(t, child.wait(ctx))
					case "closed":
						must(t, socket.Close())
					case "error":
						return socket, ErrLaunch
					case "cancelled":
						cancel()
					case "approval":
						must(t, os.Rename(x.b.file(), x.b.file()+".old"))
					}
					return socket, nil
				}}, path, !incoming, &mu)
				got, err := pathData.Open(ctx)
				if what == "valid" || incoming {
					if got != socket || err != nil {
						t.Fatal("rejected verified endpoint", err)
					}
				} else if got != nil || err != ErrObservation || socket.SetDeadline(time.Now()) == nil {
					t.Fatal("returned a stale or unclosed socket")
				}
				return nil
			}))
		})
	}
}

func TestNativePeerTransferRequiresCurrentLocalApproval(t *testing.T) {
	for _, what := range []string{"source", "incoming", "locked", "bad request", "scope", "wrong placement", "missing socket", "storage mismatch", "storage lost"} {
		t.Run(what, func(t *testing.T) {
			x := newObservation(t)
			backing := mos.DirectDevice
			x.h.host.system.protection = func(context.Context, string, string, *os.File) mos.Protection { return backing }
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			plan := observationPlan(t, x)
			source := what != "incoming"
			if !source {
				x.h.reader = incomingQuery{x.h.reader}
				plan.Source, plan.Destination = plan.Destination, plan.Source
			}
			approved := migration.LiveApproval{Request: uuid.NewString(), Initiator: plan.Source, Plan: plan}
			approvalChecks := 0
			approved.Current = func(ctx context.Context, request, initiator string, local migration.LivePlan) error {
				approvalChecks++
				if what == "locked" || request != approved.Request || initiator != approved.Initiator || local != approved.Plan {
					return ErrObservation
				}
				return ctx.Err()
			}
			state, left := net.Pipe()
			disk, right := net.Pipe()
			defer left.Close()
			defer right.Close()
			never := func(context.Context) (*net.UnixConn, error) {
				t.Fatal("native socket opened before transport")
				return nil, ErrObservation
			}
			paths := vmchannel.DataPaths{State: vmchannel.DataPath{Wire: state, Open: never}, Disk: vmchannel.DataPath{Wire: disk, Open: never}}
			switch what {
			case "scope":
				must(t, os.Rename(x.b.file(), x.b.file()+".moved"))
			case "bad request":
				approved.Request = "../x"
			case "wrong placement":
				approved.Plan.Workload = uuid.NewString()
			case "storage mismatch":
				approved.Plan.SourceEncrypted, approved.Plan.DestinationEncrypted = true, true
			case "missing socket":
				paths.State.Open = nil
			}
			called := false
			err := x.h.runTransfer(ctx, "orbit", source, approved, paths, func(p processProof, a migration.LiveApproval, protected vmchannel.DataPaths) error {
				defer protected.Close()
				called = true
				if a.Current(ctx, a.Request, a.Initiator, a.Plan) != nil || approvalChecks < 2 {
					t.Fatal("lost local check")
				}
				must(t, x.release.Close())
				must(t, p.peer.handle.wait(ctx))
				if a.Current(ctx, a.Request, a.Initiator, a.Plan) == nil {
					t.Fatal("vacated local process permitted")
				}
				if what == "storage lost" {
					backing = mos.UnknownProtection
				}
				return nil
			})
			want := what == "source" || what == "incoming"
			if (err == nil) != want || called != (want || what == "storage lost") {
				t.Fatal("unexpected transfer permission", err)
			}
			if left.SetDeadline(time.Now()) == nil || right.SetDeadline(time.Now()) == nil {
				t.Fatal("leaked connections")
			}
		})
	}
}
