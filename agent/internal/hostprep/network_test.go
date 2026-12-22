package hostprep

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

const spare = `{"name":"enp4s0","mac":"02:00:00:00:00:34","label":"private-label","type":"ethernet","mode":null,"interfaces":[],"ipv4":[],"ipv6":[],"vlans":[],"mtu":1600,"hw_addr":null,"status":"enabled"}`

func portFile(row string) []byte {
	return []byte(`{"interfaces":[` + row + `],"services":{"other":"private-service"}}`)
}

func TestNetworkPortSavedAssignments(t *testing.T) {
	r, f := fixture(UntaggedBridge)
	replace := func(a, b string) string {
		t.Helper()
		got := strings.Replace(spare, a, b, 1)
		if got == spare {
			t.Fatal("fixture mismatch", a)
		}
		return got
	}
	for _, tc := range []struct {
		label, row string
		want       savedPort
	}{
		{"empty", "", portUnknown},
		{"missing", "null", portUnknown},
		{"plain", spare, portPlain},
		{"boot addresses", `{"name":"enp4s0","mac":"02:00:00:00:00:34","type":"ethernet","mode":null,"interfaces":[],"ipv4":[{"dhcp":true}],"ipv6":[]}`, portConfigured},
		{"boot empty", `{"name":"enp4s0","mac":"02:00:00:00:00:34","type":"ethernet","mode":null,"interfaces":[],"ipv4":[],"ipv6":[]}`, portUnknown},
		{"missing status", replace(`,"status":"enabled"`, ""), portUnknown},
		{"null status", replace(`"enabled"`, "null"), portUnknown},
		{"empty status", replace(`"enabled"`, `""`), portUnknown},
		{"missing vlan list", replace(`,"vlans":[]`, ""), portUnknown},
		{"no mtu", replace("1600", "null"), portPlain},
		{"bad mtu", replace("1600", "1500"), portMismatch},
		{"new interface", replace("enp4s0", "eno1"), portMismatch},
		{"other mac", replace(":34", ":35"), portMismatch},
		{"spoofed", replace(`"hw_addr":null`, `"hw_addr":"02:00:00:00:00:34"`), portMismatch},
		{"duplicate name", spare + "," + spare, portUnknown},
		{"case alias", spare + "," + replace("enp4s0", "ENP4S0"), portUnknown},
		{"duplicate key", replace(`"status":`, `"Status":"disabled","status":`), portUnknown},
		{"unknown field", replace(`"mode":`, `"other":true,"mode":`), portUnknown},
		{"incomplete", replace(`"ipv6":[]`, `"ipv6":null`), portUnknown},
		{"unavailable", replace("enabled", "orphan"), portDisabled},
		{"disabled", replace("enabled", "disabled"), portDisabled},
		{"member", replace("ethernet", "bridged"), portMember},
		{"bond", replace("ethernet", "bonded"), portMember},
		{"dhcp", replace(`"ipv4":[]`, `"ipv4":[{"dhcp":true}]`), portConfigured},
		{"static", replace(`"ipv6":[]`, `"ipv6":[{"address":"private-address"}]`), portConfigured},
		{"tag", replace(`"vlans":[]`, `"vlans":[{"vlan_id":47}]`), portConfigured},
		{"existing bridge", spare + `,{"name":"br47","type":"bridge","interfaces":["eth1"]}`, portCollision},
		{"disabled bond", spare + `,{"name":"bond0","type":"bond","interfaces":["enp4s0"],"status":"disabled"}`, portMember},
		{"other mac alias", spare + `,{"name":"eth2","type":"ethernet","mac":"02:00:00:00:00:34","interfaces":[]}`, portMismatch},
		{"malformed members", spare + `,{"name":"br77","type":"bridge","interfaces":null}`, portUnknown},
		{"unknown role", spare + `,{"name":"eth9","type":"other","interfaces":[]}`, portUnknown},
	} {
		t.Run(tc.label, func(t *testing.T) {
			raw := portFile(tc.row)
			if actual := classifyPort(raw, *r.Network, f.Link); actual != tc.want {
				t.Fatal("wrong classification", actual, tc.want)
			}
			s := newSurvey(t)
			s.network = func() ([]byte, error) { return raw, nil }
			for _, op := range []Operation{UntaggedBridge, Bridge} {
				q, _ := fixture(op)
				facts, err := s.Observe(t.Context(), q)
				if err != nil || facts.Complete || facts.Link == nil || facts.Link.UnusedByHost || facts.Link.saved != tc.want {
					t.Fatal("survey", err)
				}
				v, proof, err := Evaluate(q, facts)
				if err != nil || v.Blocked == "" || v.NoChange || proof != "" {
					t.Fatal("saved settings authorized an operation", err)
				}
				if tc.want != portPlain && !strings.Contains(v.After, "unchanged") {
					t.Fatal("suggested reassigning a port")
				}
				if tc.want == portPlain && op == Bridge && !strings.Contains(v.Blocked, "tagged interface") {
					t.Fatal("tagged topology not explained")
				}
				b, err := json.Marshal(v)
				if err != nil || strings.Contains(string(b), "private-") || strings.Contains(string(b), "eth9") || strings.Contains(string(b), "bond0") {
					t.Fatal("unrelated data in preview")
				}
			}
		})
	}
}

func TestNetworkPortRechecksSettingsAndUsage(t *testing.T) {
	r, _ := fixture(UntaggedBridge)
	for _, mode := range []string{"changed file", "lost file", "unreadable", "changed route", "changed carrier", "canceled", "used route", "existing bridge", "alias"} {
		t.Run(mode, func(t *testing.T) {
			s := newSurvey(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reads, probes := 0, 0
			raw := portFile(spare)
			s.network = func() ([]byte, error) {
				reads++
				if mode == "unreadable" || reads > 1 && mode == "lost file" {
					return nil, errors.New("private path")
				}
				if mode == "changed file" && reads > 1 {
					raw[0] = ' '
				}
				return raw, nil
			}
			do := s.run
			s.run = func(c context.Context, args ...string) ([]byte, error) {
				if args[2] == "address" {
					probes++
					if probes == 2 && mode == "changed route" || mode == "used route" {
						s.v6 = `[{"nexthops":[{"dev":"enp4s0"}]}]`
					}
					if probes == 1 && mode == "changed carrier" {
						testutil.WriteFile(t, filepath.Join(s.sys, "net/enp4s0/carrier"), "0")
					}
					if probes == 2 && mode == "canceled" {
						cancel()
					}
				}
				return do(c, args...)
			}
			if mode == "existing bridge" {
				testutil.WriteFile(t, filepath.Join(s.sys, "net/br47/mtu"), "1500")
			}
			if mode == "alias" {
				testutil.WriteFile(t, filepath.Join(s.sys, "net/enp4s0.0/mtu"), "1500")
			}
			f, err := s.Observe(ctx, r)
			switch mode {
			case "changed file", "lost file", "changed route", "changed carrier", "canceled":
				if err != ErrSurvey || f.Link != nil {
					t.Fatal("accepted changed settings or link", mode, err)
				}
			default:
				if err != nil || f.Link == nil {
					t.Fatal("preview", err)
				}
				if mode == "alias" && !f.Link.NamesFree || mode == "existing bridge" && f.Link.NamesFree || mode == "used route" && f.Link.Unassigned {
					t.Fatal("wrong live evidence")
				}
				v, p, err := Evaluate(r, f)
				if err != nil || v.Blocked == "" || p != "" || strings.Contains(v.Blocked, "private") {
					t.Fatal("ambiguous or revealing result")
				}
				if mode == "unreadable" && (reads != 1 || f.Link.saved != portUnknown) || mode != "unreadable" && (reads != 2 || probes != 2) {
					t.Fatal("wrong number of checks", reads, probes)
				}
			}
		})
	}
}

func TestNetworkPortApprovalsAreSeparate(t *testing.T) {
	r, f := fixture(UntaggedBridge)
	tagged, _ := fixture(Bridge)
	view, a, err := Evaluate(r, f)
	_, b, e := Evaluate(tagged, f)
	if err != nil || e != nil || a == b || !validDigest(a) || !validDigest(b) || Target(r, f.Link.MAC) == Target(tagged, f.Link.MAC) ||
		!strings.Contains(view.After, "untagged") || strings.Contains(view.After, r.Network.Port+".0") {
		t.Fatal("ambiguous attachment")
	}
	for _, pair := range []struct {
		q     Request
		proof string
	}{{r, b}, {tagged, a}} {
		h := &localTest{f: f}
		_, err := simulatedEngine(h).Submit(t.Context(), f.Node, "mos-admin/operator", pair.q, pair.proof, "", "")
		if err != ErrChanged || h.calls != 0 || h.r.ID != "" {
			t.Fatal("approval crossed network type")
		}
	}
	if _, _, err := Evaluate(Request{Operation: UntaggedBridge, Network: tagged.Network}, f); err != ErrRequest {
		t.Fatal("accepted tag on plain operation")
	}
	r.Network.Port = "abcdefghijklmno"
	if !r.Valid() {
		t.Fatal("full length untagged port rejected")
	}
	r.Network.MTU = 9001
	if r.Valid() {
		t.Fatal("unsafe MTU")
	}
}
