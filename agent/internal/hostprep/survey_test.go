package hostprep

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

type observations struct {
	Survey
	wire, v4, v6, disks string
}

const diskRow = `{"name":"vdc","type":"disk","maj:min":"253:32","size":8589934592,"wwn":"0x5000000000000001","ro":false,"rm":false,"fstype":null,"uuid":null,"pttype":null,"mountpoints":[null]}`

func newSurvey(t *testing.T) *observations {
	t.Helper()
	root := testutil.TempDir(t)
	for _, dir := range []string{"net/enp4s0/device", "net/lo", "net/br0", "block/vdc/holders", "block/vdc1", "block/loop0"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	testutil.WriteFile(t, filepath.Join(root, "block/vdc/dev"), "253:32\n")
	for name, value := range map[string]string{"ifindex": "5", "iflink": "5", "mtu": "1600", "type": "1", "flags": "0x1003", "address": "02:00:00:00:00:34", "carrier": "1"} {
		testutil.WriteFile(t, filepath.Join(root, "net/enp4s0", name), value+"\n")
	}
	s := &observations{wire: `[{"ifname":"enp4s0","address":"02:00:00:00:00:34","ifindex":5,"addr_info":[]}]`, v4: "[]", v6: "[]", disks: `{"blockdevices":[` + diskRow + `]}`}
	s.sys = root
	s.mountInfo = filepath.Join(root, "mountinfo")
	s.mountTable(t, "")
	s.run = func(ctx context.Context, args ...string) ([]byte, error) {
		switch strings.Join(args, " ") {
		case "/sbin/ip -j address show":
			return []byte(s.wire), nil
		case "/sbin/ip -j -4 route show table all":
			return []byte(s.v4), nil
		case "/sbin/ip -j -6 route show table all":
			return []byte(s.v6), nil
		case "/usr/bin/lsblk --json --tree --bytes --output NAME,TYPE,MAJ:MIN,SIZE,WWN,RO,RM,FSTYPE,UUID,PTTYPE,MOUNTPOINTS,PKNAME,PTUUID,PARTUUID":
			return []byte(s.disks), nil
		default:
			t.Fatalf("unexpected command %v", args)
		}
		return nil, ErrSurvey
	}
	return s
}

func (s *observations) mountTable(t *testing.T, entries string) {
	t.Helper()
	testutil.WriteFile(t, s.mountInfo, "1 0 0:1 / / rw - rootfs rootfs rw\n"+entries)
}

func TestLocalSurveyCannotAuthorize(t *testing.T) {
	s := newSurvey(t)
	options, err := s.Options(t.Context())
	if err != nil || !slices.Equal(options.Ports, []string{"enp4s0"}) || !slices.Equal(options.Disks, []string{"vdc"}) {
		t.Fatal(options, err)
	}
	for _, op := range []Operation{Bridge, UntaggedBridge, Mount, Create} {
		r, _ := fixture(op)
		f, err := s.Observe(t.Context(), r)
		if err != nil || f.Complete {
			t.Fatal(op, f, err)
		}
		view, proof, err := Evaluate(r, f)
		if err != nil || view.Blocked == "" || proof != "" || view.Identity == "" {
			t.Fatal(view, proof, err)
		}
	}
	r, _ := fixture(Bridge)
	s.v6 = `[{"nexthops":[{"dev":"enp4s0"}]}]`
	f, err := s.Observe(t.Context(), r)
	if err != nil || f.Link.Unassigned {
		t.Fatal("missed IPv6 path")
	}
	s.v6 = "[]"
	s.v4 = `[{"dev":"enp4s0"}]`
	f, err = s.Observe(t.Context(), r)
	if err != nil || f.Link.Unassigned {
		t.Fatal("missed IPv4 path")
	}
	s.v4 = "[]"
	s.wire = strings.Replace(s.wire, "[]", `[{"local":"private-address"}]`, 1)
	f, err = s.Observe(t.Context(), r)
	if err != nil || f.Link.Unassigned {
		t.Fatal("missed address")
	}
	v, _, _ := Evaluate(r, f)
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "private-address") {
		t.Fatal("address in local view")
	}
}

func TestLocalSurveyDoesNotAssumeEmpty(t *testing.T) {
	s := newSurvey(t)
	r, _ := fixture(Create)
	for _, bad := range []string{"null", "{}", `{"blockdevices":[` + diskRow + "," + diskRow + "]}", strings.Replace(s.disks, "253:32", "253:17", 1), strings.Replace(s.disks, `"mountpoints"`, `"missing"`, 1), strings.Repeat(" ", maxOutput+1) + s.disks} {
		old := s.disks
		s.disks = bad
		if _, err := s.Observe(t.Context(), r); err != ErrSurvey {
			t.Fatal("ambiguous disk")
		}
		s.disks = old
	}
	s.disks = strings.Replace(s.disks, "[null]", `["/private-mount"]`, 1)
	s.mountTable(t, "2 1 253:32 / /private-mount rw - ext4 volume rw\n")
	f, err := s.Observe(t.Context(), r)
	if err != nil || f.Disk.Unmounted {
		t.Fatal("mounted disk")
	}
	s.mountTable(t, "")
	s.disks = `{"blockdevices":[` + diskRow + "," + strings.Replace(diskRow, "vdc", "vdd", 1) + "]}"
	f, err = s.Observe(t.Context(), r)
	if err != nil || f.Disk.Unique {
		t.Fatal("duplicate device")
	}
	s.run = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("sensitive device output") }
	if _, err := s.Observe(t.Context(), r); err != ErrSurvey {
		t.Fatal("unsanitized probe error")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Observe(ctx, r); err != ErrSurvey {
		t.Fatal("cancelled survey")
	}
	var b bounded
	if _, err := io.Copy(&b, strings.NewReader(strings.Repeat("z", maxOutput+1))); err != ErrSurvey || b.buf.Len() > maxOutput {
		t.Fatal("output limit bypassed")
	}
}
