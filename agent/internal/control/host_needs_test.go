package control

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestHostNeedsRequireNewMoveReview(t *testing.T) {
	a, b, _ := againHosts(t)
	mappedHost(t, a, "br0", 10, 42, 1500, true)
	mappedHost(t, b, "br9", 20, 42, 1500, false)
	approveBridge(t, a.s, "br0", "office")
	q := Command{Node: a.id.NodeID, Operation: "plan", Kind: "lxc", Name: "guest", Destination: b.id.NodeID, RequestedBy: "admin"}
	p, err := runReviewTask(t, a, "admin", q)
	must(t, err)
	if p.HostNeeds == nil || !p.HostNeeds.Network || p.HostNeeds.Segment == nil || *p.HostNeeds.Segment != (networkSegment{"office", 1500, 42}) ||
		p.Ready || p.ReviewID != "" || p.Blocked != errSegmentMissing.Error() || p.HostNeeds.Pool {
		t.Fatal("missing signed segment requirement", p.HostNeeds, p.Blocked)
	}
	raw, _ := json.Marshal(p.HostNeeds)
	for _, private := range []string{"eth10", "eth20", "br0", "br9", "review", "02:00", "address", "device", "port", "identity"} {
		if strings.Contains(string(raw), private) {
			t.Fatal("host detail escaped", private)
		}
	}
	book, err := b.s.segments()
	if err != nil || len(book.Bindings) != 0 {
		t.Fatal("planning changed a bridge")
	}
	approveBridge(t, b.s, "br9", "office")
	b.s.plan.space = 1024
	p, err = runReviewTask(t, a, "admin", q)
	must(t, err)
	if p.HostNeeds == nil || !p.HostNeeds.Pool || p.HostNeeds.Network || p.Ready || p.ReviewID != "" || p.ArchiveMiB == nil ||
		p.ExpandedMiB == nil || p.HostNeeds.RequiredMiB != *p.ArchiveMiB+*p.ExpandedMiB {
		t.Fatal("wrong storage requirement", p.HostNeeds, p.Blocked)
	}
	b.s.plan.space = 10 << 30
	p, err = runReviewTask(t, a, "admin", q)
	must(t, err)
	if !p.Ready || !id(p.ReviewID) || p.HostNeeds != nil {
		t.Fatal("fresh plan did not check the approved bridge and restored space")
	}
}

func TestHostNeedsAreNotMappings(t *testing.T) {
	seg := networkSegment{"office", 1500, 42}
	ask := planAsk{Kind: "lxc", Segment: &seg}
	for _, f := range []planFacts{{NeedsSegment: true, Network: &networkRoute{}}, {NeedsSegment: true, MappingRevision: "x"}} {
		if !errors.Is(networkAnswer(ask, f), errProfileNetwork) {
			t.Fatal("ambiguous routing")
		}
	}
	if !errors.Is(networkAnswer(planAsk{}, planFacts{NeedsSegment: true}), errProfileNetwork) {
		t.Fatal("unsolicited requirement")
	}
	if n := destinationNeeds(MovePlan{Kind: "lxc"}, planFacts{Reasons: []string{"insufficient or unknown staging space"}}); n != nil {
		t.Fatal("unknown sizes treated as insufficient space")
	}
	if n := destinationNeeds(MovePlan{Kind: "lxc"}, planFacts{StorageIssue: true}); n == nil || !n.Pool || n.RequiredMiB != 0 {
		t.Fatal("missing native mapping")
	}
}
