package vmguard

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/config"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/identity"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

// Export synthetic inputs to the external integration test only. No
// alternate constructor for native sources or slots in the built agent.
type QueueFixture struct {
	Source                  StoppedSource
	Target                  StoppedTarget
	Order                   StoppedOrder
	Left, Right, Controller *config.Config
	Send, Receive           NativeExclusion
	Reopen                  func(*testing.T, bool) *StoppedCatalog
	WithholdOrder           func(*testing.T)
	Verify                  func(*testing.T, bool)
	Fenced                  func(*testing.T)
	Positions               func(*testing.T, string, string)
	Phase                   func(bool) string
	Unfenced                func(*testing.T)
	Partial                 func() int64
	Enroll                  func(bool, func())
	Preflight               func(context.Context, StoppedProposal) error
}

func NewQueueFixture(t *testing.T, third bool) QueueFixture {
	role := "source"
	if third {
		role = "third"
	}
	return newQueueFixture(t, newRoute(t), role, true)
}

func NewReceivingFixture(t *testing.T) QueueFixture {
	return newQueueFixture(t, newRoute(t), "destination", true)
}

// The test keeps the expected order for comparison. Neither host has
// a published order when the workers begin their own agreement.
func NewProposalFixture(t *testing.T, role string) QueueFixture {
	return newQueueFixture(t, newRoute(t), role, false)
}

func NewUnfencedFixture(t *testing.T, role string) QueueFixture {
	return newQueueFixture(t, routeFixture(t, false), role, false)
}

func newQueueFixture(t *testing.T, x routeCase, role string, agreed bool) QueueFixture {
	t.Helper()
	origin := x.owner.Node
	if role == "destination" {
		origin = x.receiver.Node
	}
	var controller *config.Config
	if role == "third" {
		_, dir, c := testMember(t)
		origin = c.NodeID
		for i, state := range []string{x.send.StateDir, x.receiveReview.StateDir} {
			node, err := identity.Existing(state)
			must(t, err)
			pairMember(t, state, c, 3)
			pairMember(t, dir, node, i+1)
		}
		controller = config.Defaults()
		controller.StateDir = dir
		controller.MOSReleasePath = filepath.Join(filepath.Dir(dir), "release")
		testutil.WriteFile(t, controller.MOSReleasePath, `{"version":"0.6.3","channel":"stable"}`)
	}
	p := permittedMove{routeCase: x, source: StoppedRequest{StateDir: x.send.StateDir}, targetRequest: StoppedRequest{StateDir: x.receiveReview.StateDir}}
	leftBook, rightBook := p.localBooks(t)
	if agreed {
		p.source.Order = p.agreeOrder(t, leftBook, rightBook, origin)
	} else {
		p.source.Order = x.orderFor(t, origin).source.Order
	}
	cfg := func(f fixture, dir string) *config.Config {
		c := config.Defaults()
		c.StateDir = dir
		c.PoolsRoot = filepath.Dir(f.a.Pool)
		c.LogPool = filepath.Base(f.a.Pool)
		c.MountInfoPath = f.s.mountinfo
		c.MOSReleasePath = filepath.Join(c.PoolsRoot, "release")
		testutil.WriteFile(t, c.MOSReleasePath, `{"version":"0.6.3","channel":"stable"}`)
		return c
	}
	verify := func(t *testing.T, complete bool) {
		if !complete {
			p.positions(t, "fenced", "")
			st, err := os.Stat(p.path())
			if err != nil || st.Size() < 200000 || st.Size() > 400000 {
				t.Fatal("no usable partial copy", err)
			}
			return
		}
		p.positions(t, "transferred", "owner")
		got, err := os.ReadFile(p.dst.d.disk)
		if err != nil || string(got) != string(p.data) {
			t.Fatal("destination disk mismatch", err)
		}
	}
	var sourceApproval, receiverApproval sync.Once
	return QueueFixture{
		Preflight: exactProposal(StoppedProposal{p.source.Order.Request, origin, p.intent}),
		Enroll: func(source bool, store func()) {
			if !agreed {
				return
			}
			if source {
				sourceApproval.Do(store)
			} else {
				receiverApproval.Do(store)
			}
		},
		WithholdOrder: func(t *testing.T) {
			path := filepath.Join(p.owner.Dir, orderName(p.source.Order.Request))
			must(t, os.Rename(path, path+".withheld"))
		},
		Reopen: func(t *testing.T, left bool) *StoppedCatalog {
			if left {
				return leftBook.open(t)
			}
			return rightBook.open(t)
		},
		Source: p.stopped(), Target: p.target, Order: p.source.Order,
		Left: cfg(p.src, p.source.StateDir), Right: cfg(p.dst, p.targetRequest.StateDir),
		Controller: controller, Send: p.sending, Receive: p.receiving, Verify: verify,
		Fenced:    func(t *testing.T) { p.positions(t, "fenced", "") },
		Positions: p.positions,
		Phase: func(source bool) string {
			l := p.receiver
			if source {
				l = p.owner
			}
			phase, _, err := l.Observation(p.intent.Workload)
			if err != nil {
				return ""
			}
			return phase
		},
		Unfenced: p.unfenced,
		Partial: func() int64 {
			if st, err := os.Stat(p.path()); err == nil {
				return st.Size()
			}
			return 0
		},
	}
}
