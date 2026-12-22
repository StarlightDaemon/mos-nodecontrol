package hostprep

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/jsoncheck"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/mos"
)

// Survey reads kernel observations and saved MOS assignments on demand.
// Never use the interface or pool list handlers here. Both may save settings.
// This reader cannot establish all assignments, designate a disposable disk
// or authorize a change. There is deliberately no ApplyHost method.
type Survey struct {
	sys       string
	mountInfo string
	run       func(context.Context, ...string) ([]byte, error)
	registry  func() ([]byte, error)
	network   func() ([]byte, error)
	mount     func(string, string, string) (uint64, error)
}

type Options struct {
	Ports []string `json:"ports"`
	Disks []string `json:"disks"`
}

var ErrSurvey = errors.New("cannot verify local hardware. Check the devices on this server")

func (s Survey) root() string {
	if s.sys != "" {
		return s.sys
	}
	return "/sys/class"
}

func directory(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }
func missing(p string) bool   { _, err := os.Lstat(p); return errors.Is(err, os.ErrNotExist) }

// List names only. A displayed name is never a safety decision.
func (s Survey) Options(ctx context.Context) (Options, error) {
	out := Options{Ports: []string{}, Disks: []string{}}
	for _, class := range []string{"net", "block"} {
		base := filepath.Join(s.root(), class)
		list, err := os.ReadDir(base)
		if err != nil || len(list) > 4096 {
			return Options{}, ErrSurvey
		}
		for _, e := range list {
			if ctx.Err() != nil {
				return Options{}, ErrSurvey
			}
			name := e.Name()
			if class == "net" && portName.MatchString(name) && name != "lo" && directory(filepath.Join(base, name, "device")) {
				out.Ports = append(out.Ports, name)
			}
			if class == "block" && blockName.MatchString(name) && missing(filepath.Join(base, name, "partition")) {
				out.Disks = append(out.Disks, name)
			}
		}
	}
	if len(out.Ports) > 128 || len(out.Disks) > 256 {
		return Options{}, ErrSurvey
	}
	return out, nil
}

const maxOutput = 1 << 20

type bounded struct{ buf bytes.Buffer }

func (b *bounded) Write(p []byte) (int, error) {
	if len(p) > maxOutput-b.buf.Len() {
		return 0, ErrSurvey
	}
	return b.buf.Write(p)
}

func (s Survey) json(ctx context.Context, out any, args ...string) error {
	if ctx.Err() != nil {
		return ErrSurvey
	}
	var data []byte
	if s.run != nil {
		var err error
		data, err = s.run(ctx, args...)
		if err != nil {
			return ErrSurvey
		}
	} else {
		var b bounded
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/nonexistent"}
		cmd.WaitDelay = time.Second
		cmd.Stdout = &b
		cmd.Stderr = io.Discard
		if cmd.Run() != nil {
			return ErrSurvey
		}
		data = b.buf.Bytes()
	}
	if ctx.Err() != nil || len(data) > maxOutput || !jsoncheck.UniqueKeys(data) || json.Unmarshal(data, out) != nil {
		return ErrSurvey
	}
	return nil
}

func (s Survey) Observe(parent context.Context, r Request) (Facts, error) {
	if !r.Valid() {
		return Facts{}, ErrRequest
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	options, err := s.Options(ctx)
	if err != nil {
		return Facts{}, ErrSurvey
	}
	if r.Network != nil {
		if !slices.Contains(options.Ports, r.Network.Port) {
			return Facts{}, ErrSurvey
		}
		link, err := s.observePort(ctx, *r.Network)
		if err != nil || ctx.Err() != nil {
			return Facts{}, ErrSurvey
		}
		return Facts{Link: link}, nil
	}
	if !slices.Contains(options.Disks, r.Pool.Disk) {
		return Facts{}, ErrSurvey
	}
	var before []byte
	if r.Operation == Mount {
		// A missing or unreadable index still permits a blocked hardware
		// preview. It never establishes an existing registration.
		if data, readErr := s.registration(); readErr == nil {
			before = bytes.Clone(data)
		}
	}
	d, err := s.inspectDisk(ctx, *r.Pool)
	if err != nil || ctx.Err() != nil {
		return Facts{}, ErrSurvey
	}
	if r.Operation == Mount && len(before) != 0 {
		d.matchPool(*r.Pool, before)
		if d.poolMounts > 0 && d.RegistrationMatches {
			mounted := s.observeMount(r, d)
			again, err := s.inspectDisk(ctx, *r.Pool)
			if err != nil {
				return Facts{}, ErrSurvey
			}
			again.matchPool(*r.Pool, before)
			if !reflect.DeepEqual(d, again) {
				return Facts{}, ErrSurvey
			}
			d.Mounted = mounted
		}
		after, err := s.registration()
		if err != nil || !bytes.Equal(before, after) || ctx.Err() != nil {
			return Facts{}, ErrSurvey
		}
	}
	return Facts{Disk: d}, nil
}

func value(dir, key string) string {
	buf, err := os.ReadFile(filepath.Join(dir, key))
	if err != nil || len(buf) > 4096 {
		return ""
	}
	return strings.TrimSpace(string(buf))
}

type addressRecord struct {
	Name      string            `json:"ifname"`
	Index     int               `json:"ifindex"`
	Address   string            `json:"address"`
	Addresses []json.RawMessage `json:"addr_info"`
}
type routeRecord struct {
	Dev  string `json:"dev"`
	Hops []struct {
		Dev string `json:"dev"`
	} `json:"nexthops"`
}

func (s Survey) inspectLink(ctx context.Context, n Network) (*Link, error) {
	base := filepath.Join(s.root(), "net")
	dir := filepath.Join(base, n.Port)
	idx, e1 := strconv.Atoi(value(dir, "ifindex"))
	mtu, e2 := strconv.Atoi(value(dir, "mtu"))
	flags, e3 := strconv.ParseUint(value(dir, "flags"), 0, 32)
	if e1 != nil || e2 != nil || e3 != nil || value(dir, "iflink") != strconv.Itoa(idx) || value(dir, "type") != "1" {
		return nil, ErrSurvey
	}
	l := &Link{Name: n.Port, Index: idx, MAC: value(dir, "address"), MTU: mtu, Physical: directory(filepath.Join(dir, "device")),
		Up: flags&1 != 0 && flags&8 == 0, Carrier: value(dir, "carrier") == "1",
		NamesFree: missing(filepath.Join(base, n.Bridge)) && (n.VLAN == 0 || missing(filepath.Join(base, n.Tagged())))}
	var addresses []addressRecord
	if s.json(ctx, &addresses, "/sbin/ip", "-j", "address", "show") != nil || len(addresses) == 0 {
		return nil, ErrSurvey
	}
	matches := 0
	for _, rec := range addresses {
		if rec.Name == n.Port {
			if rec.Index != l.Index || rec.Address != l.MAC || rec.Addresses == nil {
				return nil, ErrSurvey
			}
			matches++
			l.Unassigned = len(rec.Addresses) == 0
		}
	}
	if matches != 1 {
		return nil, ErrSurvey
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, ErrSurvey
	}
	for _, e := range entries {
		if e.Name() == "master" || strings.HasPrefix(e.Name(), "upper_") || strings.HasPrefix(e.Name(), "lower_") {
			l.Unassigned = false
		}
	}
	for _, family := range []string{"-4", "-6"} {
		var routes []routeRecord
		if s.json(ctx, &routes, "/sbin/ip", "-j", family, "route", "show", "table", "all") != nil || routes == nil {
			return nil, ErrSurvey
		}
		for _, route := range routes {
			if route.Dev == n.Port {
				l.Unassigned = false
			}
			for _, hop := range route.Hops {
				if hop.Dev == n.Port {
					l.Unassigned = false
				}
			}
		}
	}
	return l, nil
}

type blockRow struct {
	Name       string     `json:"name"`
	Kind       string     `json:"type"`
	Device     string     `json:"maj:min"`
	Bytes      uint64     `json:"size"`
	WWN        string     `json:"wwn"`
	RO         *bool      `json:"ro"`
	RM         *bool      `json:"rm"`
	Filesystem string     `json:"fstype"`
	UUID       string     `json:"uuid"`
	Table      string     `json:"pttype"`
	Mounts     []*string  `json:"mountpoints"`
	Parent     string     `json:"pkname"`
	TableID    string     `json:"ptuuid"`
	PartID     string     `json:"partuuid"`
	Children   []blockRow `json:"children"`
}

func (s Survey) inspectDisk(ctx context.Context, pool Pool) (*Disk, error) {
	name := pool.Disk
	var table struct {
		Rows []blockRow `json:"blockdevices"`
	}
	if !blockName.MatchString(name) || s.json(ctx, &table, "/usr/bin/lsblk", "--json", "--tree", "--bytes", "--output", "NAME,TYPE,MAJ:MIN,SIZE,WWN,RO,RM,FSTYPE,UUID,PTTYPE,MOUNTPOINTS,PKNAME,PTUUID,PARTUUID") != nil {
		return nil, ErrSurvey
	}
	dir := filepath.Join(s.root(), "block", name)
	holders, err := os.ReadDir(filepath.Join(dir, "holders"))
	if err != nil {
		return nil, ErrSurvey
	}
	var found *blockRow
	for i := range table.Rows {
		entry := &table.Rows[i]
		if entry.Name == name {
			if found != nil || !entry.identifiable(dir) || entry.Parent != "" || entry.PartID != "" || !missing(filepath.Join(dir, "partition")) {
				return nil, ErrSurvey
			}
			found = entry
		}
	}
	if found == nil {
		return nil, ErrSurvey
	}
	parts, err := kernelPartitions(dir)
	if err != nil {
		return nil, ErrSurvey
	}
	d := &Disk{Name: name, Device: found.Device, WWN: found.WWN, Bytes: found.Bytes, Filesystem: found.Filesystem, UUID: found.UUID,
		Whole: found.Kind == "disk", Writable: !*found.RO, Fixed: !*found.RM,
		NoChildren: len(parts) == 0 && len(found.Children) == 0 && found.Table == "" && found.TableID == "",
		NoHolders:  len(holders) == 0, Unmounted: found.unmounted()}
	var child *blockRow
	if len(parts) == 1 && parts[0] == firstPartition(name) && len(found.Children) == 1 && found.Table == "gpt" {
		child = &found.Children[0]
		if !s.attachPartition(d, found, child) {
			return nil, ErrSurvey
		}
	}
	d.Unique = uniqueBlockTree(table.Rows, found, child)
	// The block device list and the kernel must agree on both levels.
	// A missing array, a stacked mount or a different path is unknown.
	devices := []string{found.Device}
	if child != nil {
		devices = append(devices, child.Device)
	}
	path := s.mountInfo
	if path == "" {
		if s.sys != "" || s.run != nil || s.registry != nil {
			return nil, ErrSurvey
		}
		path = "/proc/self/mountinfo"
	}
	mounts, err := mos.DeviceMounts(path, devices...)
	if err != nil || !found.sameMounts(mounts[found.Device]) || child != nil && !child.sameMounts(mounts[child.Device]) {
		return nil, ErrSurvey
	}
	data := found
	if child != nil && found.unmounted() {
		data = child
	}
	paths := mounts[data.Device]
	if (child == nil || found.unmounted()) && paths["/mnt/"+pool.Name] == "/" {
		d.poolMounts = len(paths)
		d.atPool = d.poolMounts == 1
	}
	return d, nil
}
