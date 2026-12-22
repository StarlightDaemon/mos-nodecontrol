package control

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/federation"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/tasks"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmguard"
	"github.com/google/uuid"
)

type refuseVM struct{}

func (refuseVM) WithStopped(context.Context, vmguard.Approval, func() error) error {
	return vmguard.ErrTransfer
}

func TestStoppedVMControlRequiresAuthenticatedInitiator(t *testing.T) {
	a, b, c := newPeer(t, 1), newPeer(t, 2), newPeer(t, 3)
	pair(t, a, b)
	pair(t, a, c)
	session, _, _ := keepOnHost(t, a)
	must(t, a.s.Write.UseSession(session))
	grant := migration.Grant{Source: b.id.NodeID, Destination: a.id.NodeID, Workload: uuid.NewString(), Transaction: uuid.NewString(), Epoch: 2, VM: true, KeepStopped: true}
	o := vmguard.StoppedOrder{Initiator: c.id.NodeID, Request: uuid.NewString(), Offer: vmguard.DiskOffer{Grant: grant}}
	access, err := federation.AccessFor(a.s.Config.StateDir, c.id.NodeID)
	must(t, err)
	local := t.Context()
	remote := context.WithValue(local, callerAccessKey{}, access)
	if _, err = a.s.vmSubmission(remote, o); err == nil {
		t.Fatal("enabled without a guarded runtime")
	}
	calls := 0
	a.s.StoppedVM = &StoppedPlatform{Native: refuseVM{}, Current: func(context.Context, vmguard.StoppedOrder) error { return nil },
		proposal: func(context.Context, string, string, string) (vmguard.StoppedProposal, error) {
			return vmguard.StoppedProposal{Request: o.Request, Initiator: o.Initiator, Intent: grant}, nil
		},
		Target: func(context.Context, vmguard.StoppedOrder) (vmguard.StoppedTarget, error) {
			calls++
			return vmguard.StoppedTarget{}, errors.New("private native observation")
		},
		Connect: func(context.Context, vmguard.StoppedOrder) (net.Conn, error) {
			t.Fatal("opened wire during review")
			return nil, nil
		}}
	a.s.StoppedVM.catalog = &vmguard.StoppedCatalog{}
	if _, _, err := a.s.localVMAdministrator(local, o.Request); err != nil {
		t.Fatal("local administrator unavailable")
	}
	if plan, err := a.s.RecoverStoppedProposal(remote, StoppedPlanFor(o), uuid.NewString()); err != tasks.ErrVMTask || plan != (StoppedPlan{}) {
		t.Fatal("peer reapproved local work")
	}
	if _, _, err := a.s.localVMAdministrator(remote, o.Request); err != tasks.ErrVMTask ||
		a.s.RecordStoppedProposal(remote, vmguard.StoppedProposal{Request: o.Request, Initiator: o.Initiator, Intent: grant}) != tasks.ErrVMTask ||
		a.s.WithdrawStoppedProposal(remote, o.Request) != tasks.ErrVMTask {
		t.Fatal("peer acquired local administrator rights")
	}
	a.s.StoppedVM.catalog = nil
	for _, actor := range []string{b.id.NodeID, a.id.NodeID, uuid.NewString()} {
		changed := o
		changed.Initiator = actor
		if _, err = a.s.vmSubmission(remote, changed); err == nil {
			t.Fatal("spoofed initiator")
		}
	}
	if _, err = a.s.vmSubmission(local, o); err == nil {
		t.Fatal("unsigned initiator")
	}
	if _, err = a.s.ReviewStoppedVM(remote, o); err != tasks.ErrVMTask || calls != 1 {
		t.Fatal("unsafe error handling", err)
	}
	j, err := a.s.vmSubmission(remote, o)
	must(t, err)
	if j.AccessReview != access.Review || j.Principal == "" {
		t.Fatal("caller lost")
	}
	must(t, a.s.setMaintenance(true))
	if a.s.vmAuthority(local, j) == nil {
		t.Fatal("destination in maintenance")
	}
	must(t, a.s.setMaintenance(false))
	a.s.Write.Forget()
	if a.s.vmAuthority(local, j) == nil {
		t.Fatal("locked controls")
	}
	must(t, a.s.Write.UseSession(session))
	must(t, a.s.vmAuthority(local, j))
	allowLink(t, a, c, access.Allow)
	if a.s.vmAuthority(local, j) == nil {
		t.Fatal("changed dashboard link revision")
	}
	if _, err = a.s.vmSubmission(remote, o); err == nil {
		t.Fatal("old signed permissions")
	}
	if calls != 1 {
		t.Fatal("unverified work reached platform")
	}
	// A generic command must not dispatch the internal operation.
	req := httptest.NewRequest(http.MethodPost, "/control", strings.NewReader(`{"node":"local","operation":"move-stopped-vm","key":"`+uuid.NewString()+`"}`))
	out := httptest.NewRecorder()
	a.s.Local(out, req)
	if out.Code == 200 || calls != 1 {
		t.Fatal("client selected internal operation")
	}
}
