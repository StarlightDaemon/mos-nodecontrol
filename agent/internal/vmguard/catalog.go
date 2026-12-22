package vmguard

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
)

const catalogLimit = 256 << 10

// This file is local root-only boot state. It is not a config import,
// inventory export, API value or durable proof of ownership.
type catalog struct {
	Version                  int
	Boot, Node, Pool, Anchor string
	RuntimeUID, RuntimeGID   uint32
	PoolUID, PoolGID         uint32
	Protection, Authority    string
	Guests                   []catalogGuest
	Encrypted                bool `json:",omitempty"`
}
type catalogGuest struct {
	Name, UUID, Workload, Disk, Binding string
	Bytes                               uint64
}

func (catalog) String() string          { return "[private VM catalog]" }
func (c catalog) GoString() string      { return c.String() }
func (catalogGuest) String() string     { return "[private VM catalog entry]" }
func (g catalogGuest) GoString() string { return g.String() }

func digest32(s string) ([32]byte, bool) {
	var d [32]byte
	if len(s) != 64 {
		return d, false
	}
	n, err := hex.Decode(d[:], []byte(s))
	return d, n == 32 && err == nil && d != ([32]byte{}) && hex.EncodeToString(d[:]) == s
}

// All guests in a catalog use one pool, one dedicated directory and a
// separate private authority subdirectory. The disk name is one component.
func (c catalog) location() (string, string) {
	pool := filepath.Join("/mnt", c.Pool)
	return pool, filepath.Join(pool, c.Anchor, "authority")
}

func (c catalog) valid() bool {
	_, ok := digest32(c.Authority)
	return ok && c.layoutOK()
}

func (c catalog) layoutOK() bool {
	if c.Version != 1 && c.Version != 2 || (c.Version == 2) != c.Encrypted ||
		!canonical(c.Boot) || !canonical(c.Node) || !component.MatchString(c.Pool) || !component.MatchString(c.Anchor) ||
		c.RuntimeUID == 0 || c.RuntimeUID >= 65534 || c.RuntimeGID == 0 || c.RuntimeGID >= 65534 || len(c.Guests) == 0 || len(c.Guests) > 256 {
		return false
	}
	switch c.Anchor {
	case "docker", "lxc", "nodecontrol-apps":
		return false
	}
	if c.Protection == "" {
		if c.PoolUID != 0 || c.PoolGID != 0 {
			return false
		}
	} else {
		p := ProtectedRoot{name: c.Anchor, uid: c.PoolUID, gid: c.PoolGID}
		if _, ok := digest32(c.Protection); !ok || !p.usable(c.RuntimeUID) {
			return false
		}
	}
	prior := ""
	ids, workloads, bindings := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, g := range c.Guests {
		if _, ok := digest32(g.Binding); !ok || g.Name <= prior || !vmName.MatchString(g.Name) || !canonical(g.UUID) || !canonical(g.Workload) ||
			!component.MatchString(g.Disk) || !strings.HasSuffix(g.Disk, ".raw") || g.Bytes < 512 || g.Bytes >= 1<<53 || g.Bytes%512 != 0 ||
			ids[g.UUID] || workloads[g.Workload] || bindings[g.Binding] {
			return false
		}
		ids[g.UUID], workloads[g.Workload], bindings[g.Binding] = true, true, true
		prior = g.Name
	}
	return true
}

func (c catalog) encode() ([]byte, error) {
	if !c.valid() {
		return nil, ErrLaunch
	}
	payload, err := json.Marshal(c)
	if err != nil || len(payload)+sha256.Size > catalogLimit {
		return nil, ErrLaunch
	}
	// Detect torn writes or accidental corruption. Trust comes from the
	// pinned root-only directory, the local caller and the independent ledger.
	sum := sha256.Sum256(payload)
	return append(payload, sum[:]...), nil
}
func decodeCatalog(raw []byte, boot string) (catalog, error) {
	if len(raw) <= sha256.Size || len(raw) > catalogLimit {
		return catalog{}, ErrLaunch
	}
	var c catalog
	if err := json.Unmarshal(raw[:len(raw)-sha256.Size], &c); err != nil || c.Boot != boot {
		return catalog{}, ErrLaunch
	}
	encoded, err := c.encode()
	if err != nil || !bytes.Equal(encoded, raw) {
		return catalog{}, ErrLaunch
	}
	return c, nil
}

func (s LaunchSet) catalogFor(boot string) (catalog, error) {
	return layoutAt(boot, "/mnt", s.ledger, s.gid, s.guests)
}

// layoutAt is also used for stopped move locations. A destination
// directory binding is never a disk registration for the launch hook.
func layoutAt(boot, base string, ledger migration.Ledger, gid uint32, guests map[string]LaunchGuest) (catalog, error) {
	c := catalog{Version: 1, Boot: boot, Node: ledger.Node, RuntimeGID: gid}
	for _, g := range guests {
		a := g.Approval
		parts := strings.Split(a.RelativeDisk, "/")
		if len(parts) != 4 || parts[1] != "guests" || parts[2] != a.Name {
			return catalog{}, ErrLaunch
		}
		if len(c.Guests) == 0 {
			c.Pool, c.Anchor = filepath.Base(a.Pool), parts[0]
			c.RuntimeUID, c.PoolUID, c.PoolGID = a.RuntimeUID, a.Protected.uid, a.Protected.gid
			c.Protection = a.Protected.binding()
			c.Encrypted = a.Encrypted
			if c.Encrypted {
				c.Version = 2
			}
		}
		pool := filepath.Join(base, c.Pool)
		dir := filepath.Join(pool, c.Anchor, "authority")
		if a.Pool != pool || a.Encrypted != c.Encrypted || parts[0] != c.Anchor || ledger.Dir != dir || a.RuntimeUID != c.RuntimeUID || a.Protected.binding() != c.Protection ||
			a.Protected.uid != c.PoolUID || a.Protected.gid != c.PoolGID || a.Bridge != "" || c.Protection != "" && a.Protected.name != c.Anchor {
			return catalog{}, ErrLaunch
		}
		c.Guests = append(c.Guests, catalogGuest{a.Name, a.UUID, g.Workload, parts[3], hex.EncodeToString(g.Registration.binding[:]), a.Bytes})
	}
	sort.Slice(c.Guests, func(i, j int) bool { return c.Guests[i].Name < c.Guests[j].Name })
	if !c.layoutOK() {
		return catalog{}, ErrLaunch
	}
	return c, nil
}

func (c catalog) set(protection ProtectedRoot) (LaunchSet, error) {
	if !c.valid() || protection.binding() != c.Protection || protection.uid != c.PoolUID || protection.gid != c.PoolGID ||
		c.Protection != "" && protection.name != c.Anchor {
		return LaunchSet{}, ErrLaunch
	}
	pool, dir := c.location()
	guests := make([]LaunchGuest, 0, len(c.Guests))
	for _, g := range c.Guests {
		a := Approval{Name: g.Name, UUID: g.UUID, Pool: pool, RelativeDisk: filepath.Join(c.Anchor, "guests", g.Name, g.Disk), Bytes: g.Bytes, RuntimeUID: c.RuntimeUID, Protected: protection, Encrypted: c.Encrypted}
		digest, _ := digest32(g.Binding)
		guests = append(guests, LaunchGuest{g.Workload, a, Registration{digest}})
	}
	return NewLaunchSet(migration.Ledger{Dir: dir, Node: c.Node}, guests, c.RuntimeUID, c.RuntimeGID)
}
