package control

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

// A plan reply advertises support for each reviewed request. During a
// rolling upgrade the older destination can still report its checks but
// supplies no mapping revision. A new source must issue no confirmation.
func TestReviewFieldsOnlyOnReviewedRequests(t *testing.T) {
	for _, request := range []any{
		Command{Operation: "plan"}, Command{Operation: "move"}, Command{Operation: "prepare-compose"},
		lxcPlacement{Name: "guest"}, composePlacement{Name: "app"},
		planAsk{Kind: "lxc"}, offer{Guest: migration.Guest{Kind: "lxc", Network: "br0"}},
	} {
		raw, err := json.Marshal(request)
		must(t, err)
		if strings.Contains(string(raw), "review_id") || strings.Contains(string(raw), "mapping_revision") || strings.Contains(string(raw), "network_segment") || strings.Contains(string(raw), "protected_lxc") || strings.Contains(string(raw), "protected_compose") {
			t.Fatalf("unexpected field in legacy request: %s", raw)
		}
	}
	a, b, q := reviewPeers(t)
	// Keep the bridge name present and omit its identity, the same missing
	// answer field as a pre-review destination.
	must(t, os.Rename(filepath.Join(b.s.plan.net, "br0", "address"), filepath.Join(b.s.plan.net, "br0", "unavailable")))
	f, err := b.s.planFacts(context.Background(), a.id.NodeID, planAsk{Kind: q.Kind, Name: q.Name,
		Guest: migration.Guest{Kind: q.Kind, Name: q.Name, Network: "br0"}})
	must(t, err)
	if f.MappingRevision != "" {
		t.Fatal("fixture still supplies a mapping revision")
	}
	p, err := runReviewTask(t, a, "admin", q)
	must(t, err)
	if !p.Ready || p.ReviewID != "" || p.ReviewUntil != "" {
		t.Fatal("an older destination must be advisory only")
	}
}

func TestVMGrantsNeverChangeContainerRequests(t *testing.T) {
	// Preserve the exact prior encoding inside an offer and on its own.
	for _, keep := range []bool{false, true} {
		g := migration.Grant{Transaction: "transfer", Workload: "guest", Source: "from", Destination: "to", Epoch: 2, Digest: "digest", KeepStopped: keep}
		want := `{"transaction":"transfer","workload":"guest","source":"from","destination":"to","epoch":2,"sha256":"digest"`
		if keep {
			want += `,"keep_stopped":true`
		}
		want += "}"
		raw, err := json.Marshal(g)
		must(t, err)
		if string(raw) != want {
			t.Fatalf("changed grant encoding: %s", raw)
		}
		raw, err = json.Marshal(offer{Grant: g})
		must(t, err)
		if !strings.Contains(string(raw), `"grant":`+want+",") || strings.Contains(string(raw), "virtual_machine") {
			t.Fatal("changed container offer")
		}
		for _, flags := range [][2]bool{{true, false}, {true, true}, {false, true}} {
			g.VM, g.ProtectedVM = flags[0], flags[1]
			o := offer{Grant: g}
			for _, value := range []any{g, &g, o, &o} {
				// An empty service has no client. Refuse before looking one up.
				if err := (&Service{}).rpc(context.Background(), "to", "prepare", value, nil); err != migration.ErrAuthority {
					t.Fatalf("VM request reached peer path: %v", err)
				}
			}
		}
	}
}

// A server decodes a request from another server strictly: a field it does
// not know makes it refuse the whole request. Servers of one group are
// updated one at a time, so for a while a newer server talks to an older
// one. A field added to one of these requests would then break every such
// request (a move, a plan, a deploy) until both run the same version.
//
// This test pins the fields of every strictly decoded request. When it
// fails, do not just update the list: a new field must be left out when it
// is empty (omitempty) and sent only to a server known to accept it, or go
// in a new request that older servers do not know (newerRequest in
// control.go tells their answer apart). Answers are decoded leniently, so a
// new optional field in an answer is safe. To accept a change on purpose,
// run the test with NC_UPDATE_WIRE=1.
func TestRequestsBetweenServersKeepTheirFields(t *testing.T) {
	requests := []struct {
		route string
		value any
	}{
		{"command", Command{}},
		{"compose-placement", composePlacement{}},
		{"deploy", DeployRequest{}},
		{"maintenance", RemoteRequest{}},
		{"placement", lxcPlacement{}},
		{"plan-facts", planAsk{}},
		{"preflight, prepare, commit, plan-placement", offer{}},
		{"removal-notice", removalNotice{}},
		{"terminal", terminalRequest{}},
		{"verify-activation", migration.Grant{}},
	}
	var b strings.Builder
	for _, r := range requests {
		b.WriteString(r.route + "\n")
		for _, f := range wireFields(reflect.TypeOf(r.value), "") {
			b.WriteString("  " + f + "\n")
		}
	}
	got := b.String()
	const golden = "testdata/peer-requests.golden"
	if os.Getenv("NC_UPDATE_WIRE") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("the fields of a request between servers changed; an older server refuses a request with a field it does not know (see the comment on this test).\nnow:\n%s\nrecorded:\n%s", got, want)
	}
}

// wireFields lists the JSON keys of a type as paths, sorted, with "?" after
// a key that is left out when empty.
func wireFields(t reflect.Type, prefix string) []string {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		if t == reflect.TypeOf(json.RawMessage{}) {
			return nil
		}
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t.Implements(reflect.TypeOf((*json.Marshaler)(nil)).Elem()) || reflect.PointerTo(t).Implements(reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()) {
		return nil
	}
	var out []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		name, opts, _ := strings.Cut(tag, ",")
		if name == "-" {
			continue
		}
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		if f.Anonymous && name == "" {
			out = append(out, wireFields(f.Type, prefix)...)
			continue
		}
		if name == "" {
			name = f.Name
		}
		if strings.Contains(opts, "omitempty") {
			name += "?"
		}
		out = append(out, prefix+name)
		out = append(out, wireFields(f.Type, prefix+name+".")...)
	}
	sort.Strings(out)
	return out
}
