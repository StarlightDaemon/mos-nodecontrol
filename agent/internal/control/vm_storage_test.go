package control

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/vmcheck"
)

func TestLocalVMStorageReview(t *testing.T) {
	a := newPeer(t, 1)
	desk, activity := adminDesk(t, a)
	const folder = "private-marker"
	const service = `<capabilities><host><secmodel><model>dac</model><baselabel type="kvm">+120:+121</baselabel></secmodel></host></capabilities>`
	var calls, reads, folders int
	lookup := map[string]string{"/usr/bin/id -u mos": "610", "/usr/bin/id -g mos": "611", "/usr/bin/id -u libvirt-qemu": "120", "/usr/bin/id -g libvirt-qemu": "121"}
	caps := service
	root, valid := false, true
	var failure error
	a.s.vm = vmcheck.Probe{Platform: func() (bool, bool) { return true, true }, Run: func(_ context.Context, cmd ...string) (string, error) {
		reads++
		if strings.Join(cmd, " ") != "--readonly --connect qemu:///system capabilities" {
			t.Fatal("unexpected libvirt command")
		}
		return caps, nil
	}}
	a.s.plan = &planHooks{
		native: func(_ context.Context, args ...string) (string, error) {
			calls++
			x, exists := lookup[strings.Join(args, " ")]
			if !exists {
				t.Fatal("unapproved native command")
			}
			return x, nil
		},
		vmPool: &vmPoolProbes{
			needs: func(pool string, uid, gid uint32) (bool, error) {
				if pool != a.s.Config.PoolMountPath() || uid != 610 || gid != 611 {
					t.Fatal("untrusted pool identity")
				}
				return !root, failure
			},
			inspect: func(pool, name string, uid, gid, user uint32) bool {
				folders++
				if pool != a.s.Config.PoolMountPath() || name != folder || uid != 610 || gid != 611 || user != 120 {
					t.Fatal("untrusted directory identity")
				}
				return valid
			},
		},
	}
	request := func(value string) desktopRequest {
		return desktopRequest{Action: "vm-storage", VMStorage: &vmStorageQuery{Folder: value}}
	}
	check := func(q desktopRequest, want string) {
		t.Helper()
		w := desk(q)
		if strings.Contains(w.Body.String(), folder) || strings.Contains(w.Body.String(), a.s.Config.PoolMountPath()) || strings.Contains(w.Body.String(), "libvirt-qemu") {
			t.Fatal("local details in response")
		}
		if want == "" {
			if w.Code == 200 {
				t.Fatal("invalid request accepted")
			}
			return
		}
		var view map[string]string
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil || len(view) != 1 || view["status"] != want {
			t.Fatal("incorrect status", want)
		}
	}
	if r := callDesk(t, a.s, encryptRequest(t, a.s, request(folder))); r.Code != 403 {
		t.Fatal("non-admin probe")
	}
	check(desktopRequest{Action: "vm-storage"}, "")
	for _, invalid := range []string{"../other", "a/b", "/absolute", "lxc", "docker", "nodecontrol-apps", ".", "-x", "a\n", strings.Repeat("a", 129)} {
		check(request(invalid), "")
	}
	mixed := request(folder)
	mixed.VM = &vmRequest{Name: "other"}
	check(mixed, "")
	mixed.VM = nil
	mixed.Action = "vm-list"
	check(mixed, "")
	if calls+reads+folders != 0 {
		t.Fatal("access before validation")
	}
	check(request(""), "protection-required")
	root = true
	check(request(""), "root-owned")
	check(request(folder), "wrong-policy")
	root = false
	failure = errors.New(folder)
	check(request(folder), "unknown")
	failure = nil
	if reads != 0 || folders != 0 {
		t.Fatal("unexpected lookup before root verification")
	}
	check(request(folder), "verified-folder")
	valid = false
	check(request(folder), "unverified-folder")
	caps = "<capabilities/>"
	check(request(folder), "runtime-unknown")
	for _, bad := range []string{"610", "000120", "0", "-1", "65534", "unknown"} {
		lookup["/usr/bin/id -u libvirt-qemu"] = bad
		check(request(folder), "runtime-unknown")
	}
	if reads != 3 || folders != 2 || len(*activity) != 0 {
		t.Fatal("unexpected command, folder inspection or persistent data", reads, folders)
	}
}
