package migration

import (
	"github.com/google/uuid"
	"math"
	"testing"
)

func candidate() Request {
	return Request{SourceID: uuid.NewString(), SourceMOS: "0.6.3-stable", Name: "moved", Guest: Guest{ID: uuid.NewString(), Name: "guest", Kind: "lxc", Architecture: "amd64", RequiredCPU: []string{"a"}, Memory: 10, Archive: 5, Expanded: 10, Network: "lan", MAC: "02:00:00:00:00:01", Privileged: true, Backing: "directory", Features: []string{}}, Target: Target{AcceptingWorkloads: true, ID: uuid.NewString(), MOS: "0.6.3-stable", Pool: "tank", Filesystem: "ext4", Mounted: true, Architecture: "amd64", CPU: []string{"a"}, Memory: 10, Space: 15, Names: []string{}, MACs: []string{}, Networks: []string{"lan"}}}
}
func TestPlacement(t *testing.T) {
	if r := Evaluate(candidate()); !r.Eligible {
		t.Fatal(r)
	}
	for _, change := range []func(*Request){
		func(q *Request) { q.Target.ID = q.SourceID },
		func(q *Request) { q.Target.MOS = "unknown" },
		func(q *Request) { q.Guest.RequiredCPU = nil },
		func(q *Request) { q.Target.CPU = []string{} },
		func(q *Request) { q.Target.AcceptingWorkloads = false },
		func(q *Request) { q.Target.Mounted = false },
		func(q *Request) { q.Target.Space = 14 },
		func(q *Request) { q.Guest.Archive = math.MaxUint64 },
		func(q *Request) { q.Guest.Features = nil },
		func(q *Request) { q.Guest.Features = []string{"hook"} },
		func(q *Request) { q.Target.Names = []string{q.Name} },
		func(q *Request) { q.Target.MACs = []string{q.Guest.MAC} },
		func(q *Request) { q.Target.MACs = nil },
		func(q *Request) { q.Guest.Kind = "compose" },
	} {
		q := candidate()
		change(&q)
		if Evaluate(q).Eligible {
			t.Fatal("unsafe placement accepted", q)
		}
	}
}

func TestEvacuationReservesAndStops(t *testing.T) {
	q := candidate()
	guests := []Guest{q.Guest, q.Guest, q.Guest}
	for i := range guests {
		guests[i].ID = uuid.NewString()
	}
	rows, err := PlanEvacuation(Evacuation{q.SourceID, q.SourceMOS, guests, []Target{q.Target}})
	if err != nil || len(rows) != 3 || rows[0].Status != "planned" || rows[1].Status != "blocked" || rows[2].Status != "skipped" {
		t.Fatalf("%v %v", rows, err)
	}
}

func TestReservationsMappedNamesMACsAndOverflow(t *testing.T) {
	var r Reservations
	maximum := ^uint64(0)
	g := Guest{Kind: "lxc", Memory: maximum - 1, Archive: maximum - 2, Expanded: 1}
	capacity := PlacementCapacity{Name: "one", MAC: "02:aa:00:00:00:01", Memory: maximum, Space: maximum}
	if err := r.Reserve(g, capacity); err != nil {
		t.Fatal(err)
	}
	g.Memory, g.Archive = 1, 1
	capacity.Name, capacity.MAC = "two", "02:aa:00:00:00:02"
	if r.Reserve(g, capacity) == nil {
		t.Fatal("overflowed combined disk reservation")
	}
	r = Reservations{}
	if err := r.Reserve(g, capacity); err != nil {
		t.Fatal(err)
	}
	capacity.Name, capacity.MAC = "three", "02-AA-00-00-00-02"
	if r.Reserve(g, capacity) == nil {
		t.Fatal("accepted equivalent destination MAC")
	}
	capacity.Name, capacity.MAC = "two", "02:aa:00:00:00:01"
	if r.Reserve(g, capacity) == nil {
		t.Fatal("accepted duplicate destination name")
	}
	capacity.Name, capacity.Memory, capacity.Space = "three", 2, 4
	if err := r.Reserve(g, capacity); err != nil {
		t.Fatal("failed plan consumed capacity", err)
	}
}
