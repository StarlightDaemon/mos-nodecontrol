package control

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
)

func fakeLink(t *testing.T, s *Service, name string, index, link, mtu int) {
	t.Helper()
	dir := filepath.Join(s.plan.net, name)
	for key, value := range map[string]any{
		"ifindex": index, "iflink": link, "type": 1, "carrier": 1, "flags": "0x1003",
		"address": fmt.Sprintf("02:00:00:01:00:%02x", index), "mtu": mtu,
	} {
		testutil.WriteFile(t, filepath.Join(dir, key), fmt.Sprint(value)+"\n")
	}
}

func fakeBridge(t *testing.T, s *Service, name string, index, tag, mtu int) string {
	t.Helper()
	fakeLink(t, s, name, index, index, mtu)
	dir := filepath.Join(s.plan.net, name)
	testutil.WriteFile(t, filepath.Join(dir, "bridge/vlan_filtering"), "0\n")
	physical := fmt.Sprintf("eth%d", index)
	fakeLink(t, s, physical, index+1, index+1, mtu)
	must(t, os.MkdirAll(filepath.Join(s.plan.net, physical, "device"), 0700))
	uplink := physical
	if tag != 0 {
		uplink = fmt.Sprintf("%s.%d", physical, tag)
		fakeLink(t, s, uplink, index+2, index+1, mtu)
		testutil.WriteFile(t, filepath.Join(s.plan.proc, "net/vlan", uplink), fmt.Sprintf("%s  VID: %d REORDER_HDR: 1\n Device: %s\n", uplink, tag, physical))
	}
	must(t, os.MkdirAll(filepath.Join(dir, "brif", uplink), 0700))
	testutil.WriteFile(t, filepath.Join(s.plan.net, uplink, "brport/state"), "3\n")
	testutil.WriteFile(t, filepath.Join(s.plan.net, uplink, "master/ifindex"), fmt.Sprint(index))
	return uplink
}

func approveBridge(t *testing.T, s *Service, name, label string) bridgeChoice {
	t.Helper()
	rows, err := s.bridgeChoices()
	must(t, err)
	for _, row := range rows {
		if row.Name == name {
			must(t, s.changeBridge(&bridgeChange{Name: name, Label: label, Revision: row.Revision, Confirm: true}))
			return row
		}
	}
	t.Fatal("missing bridge")
	return bridgeChoice{}
}

func TestBridgePhysicalAndVLANChecks(t *testing.T) {
	for _, tag := range []int{0, 42} {
		t.Run(fmt.Sprint(tag), func(t *testing.T) {
			dir := testutil.TempDir(t)
			s := &Service{plan: &planHooks{net: filepath.Join(dir, "net"), proc: filepath.Join(dir, "proc")}}
			port := fakeBridge(t, s, "br0", 10, tag, 1500)
			first, err := s.inspectBridge("br0")
			must(t, err)
			if first.Uplink != port || first.MTU != 1500 || first.VLAN != tag || first.fingerprint == "" {
				t.Fatalf("wrong bridge: %+v", first)
			}
			fakeLink(t, s, "veth102", 102, 103, 1500)
			must(t, os.MkdirAll(filepath.Join(s.plan.net, "br0/brif/veth102"), 0700))
			if now, err := s.inspectBridge("br0"); err != nil || first != now {
				t.Fatal("guest port invalidated approval", err)
			}
			for _, name := range []string{"../br0", "..", "lo", "eth10", strings.Repeat("x", 16)} {
				if _, err := s.inspectBridge(name); err == nil {
					t.Error("invalid bridge accepted", name)
				}
			}
			for path, bad := range map[string]string{
				"br0/flags": "0x1002", "br0/bridge/vlan_filtering": "1", "br0/iflink": "11", "br0/address": "01:00:00:00:00:00",
				port + "/brport/state": "2", port + "/master/ifindex": "91", port + "/type": "0", "eth10/carrier": "0", "eth10/mtu": "1400",
			} {
				path = filepath.Join(s.plan.net, path)
				original, err := os.ReadFile(path)
				must(t, err)
				testutil.WriteFile(t, path, bad)
				if _, err := s.inspectBridge("br0"); err == nil {
					t.Error("invalid bridge accepted", filepath.Base(path))
				}
				testutil.WriteFile(t, path, string(original))
			}
			if tag != 0 {
				file := filepath.Join(s.plan.proc, "net/vlan", port)
				orig, err := os.ReadFile(file)
				must(t, err)
				for _, bad := range []string{"VID: 4095\n Device: eth10", "VID: 42\n Device: ../../etc", "VID: 42\n Device: eth11", ""} {
					testutil.WriteFile(t, file, bad)
					if _, err := s.inspectBridge("br0"); err == nil {
						t.Error("unknown VLAN accepted")
					}
				}
				testutil.WriteFile(t, file, string(orig))
			}
			must(t, os.MkdirAll(filepath.Join(s.plan.net, "br0/brif/unknown"), 0700))
			if _, err := s.inspectBridge("br0"); err == nil {
				t.Fatal("unknown port accepted")
			}
		})
	}
}

func TestBridgeOnlyLocalAdminCanConfirmCurrentWiring(t *testing.T) {
	a := newPeer(t, 1)
	planHost(t, a, "4000000", nil, nil, nil)
	fakeBridge(t, a.s, "alpha", 10, 0, 1500)
	fakeBridge(t, a.s, "delta", 20, 42, 1500)
	desk, records := adminDesk(t, a)
	for _, action := range []string{"bridge-list", "bridge-set"} {
		if w := callDesk(t, a.s, encryptRequest(t, a.s, desktopRequest{Action: action})); w.Code != 403 {
			t.Fatal("non administrator admitted")
		}
	}
	list := func() []bridgeChoice {
		w := desk(desktopRequest{Action: "bridge-list"})
		var rows []bridgeChoice
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rows) != nil || len(rows) != 2 || strings.Contains(w.Body.String(), "02:00:") || strings.Contains(w.Body.String(), "identity") {
			t.Fatal("unsafe or incomplete bridge list", w.Code)
		}
		return rows
	}
	set := func(c bridgeChange, want int) {
		t.Helper()
		w := desk(desktopRequest{Action: "bridge-set", Bridge: &c})
		if w.Code != want {
			t.Fatalf("set got %d, expected %d: %s", w.Code, want, w.Body.String())
		}
	}
	rows := list()
	if rows[0].Name != "alpha" || rows[1].VLAN != 42 || rows[1].Uplink == "" || rows[0].Approved != nil {
		t.Fatal(rows)
	}
	c := bridgeChange{Name: "alpha", Label: "office", Revision: rows[0].Revision}
	set(c, 409)
	c.Confirm = true
	for _, bad := range []string{"", "../lab", "1", "#", "two words", "UPPER", strings.Repeat("a", 33)} {
		x := c
		x.Label = bad
		set(x, 409)
	}
	address := filepath.Join(a.s.plan.net, "eth10/address")
	testutil.WriteFile(t, address, "02:00:00:05:12:11")
	set(c, 409)
	c.Revision = list()[0].Revision
	set(c, 200)
	set(c, 409)
	rows = list()
	if !rows[0].Verified || rows[0].Approved.Label != "office" || rows[1].Approved != nil {
		t.Fatal(rows)
	}
	set(bridgeChange{Name: "delta", Label: "office", Revision: rows[1].Revision, Confirm: true}, 409)
	stat, err := os.Stat(filepath.Join(a.s.Config.StateDir, segmentsFile))
	must(t, err)
	if stat.Mode().Perm() != 0600 {
		t.Fatal("nonprivate segments")
	}
	testutil.WriteFile(t, address, "02:00:00:05:12:12")
	rows = list()
	if rows[0].Verified || rows[0].Approved == nil {
		t.Fatal("drift hidden")
	}
	set(bridgeChange{Name: "alpha", Revision: rows[0].Revision, Confirm: true, Remove: true}, 200)
	if list()[0].Approved != nil {
		t.Fatal("mapping remains")
	}
	set(c, 409)
	logs := strings.Join(*records, "\n")
	if strings.Count(logs, "network-mapping") != 2 || strings.Contains(logs, "office") || strings.Contains(logs, "alpha") {
		t.Fatal("wrong audit fields")
	}
}

func TestBridgeDamagedPrivateBookIsNotEmpty(t *testing.T) {
	n := newPeer(t, 1)
	path := filepath.Join(n.s.Config.StateDir, segmentsFile)
	entry := segmentBinding{uuid.NewString(), "br0", networkSegment{"office", 1500, 0}, strings.Repeat("0", 64)}
	b := segmentBook{1, uuid.NewString(), []segmentBinding{entry, entry}}
	must(t, writeJSON(n.s.Config.StateDir, segmentsFile, b))
	refuse := func() {
		t.Helper()
		if _, err := n.s.segments(); err != errSegmentBook {
			t.Fatal("unverifiable mappings treated as empty", err)
		}
	}
	refuse()
	b.Bindings = b.Bindings[:1]
	must(t, writeJSON(n.s.Config.StateDir, segmentsFile, b))
	if _, err := n.s.segments(); err != nil {
		t.Fatal(err)
	}
	must(t, os.Chmod(path, 0644))
	refuse()
	must(t, os.Chmod(path, 0600))
	for _, bad := range []string{"", "null", "{}", "{}{}", strings.Repeat(" ", (64<<10)+1)} {
		testutil.WriteFile(t, path, bad)
		refuse()
	}
	must(t, os.Rename(path, path+".old"))
	must(t, os.Symlink(path+".old", path))
	refuse()
}
