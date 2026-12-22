package vmguard

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/migration"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

type bootFixture struct {
	f       fixture
	l       migration.Ledger
	g       LaunchGuest
	set     LaunchSet
	guard   migration.VMGuard
	host    launchHost
	process launchProcess
}

func newBoot(t *testing.T, protected bool) *bootFixture {
	t.Helper()
	return bootOn(t, protected, uuid.NewString())
}

func bootOn(t *testing.T, protected bool, node string) *bootFixture {
	t.Helper()
	f := newFixture(t)
	if protected {
		f = protectFixture(t, f)
	}
	file := f.d.disk
	f.d = parsed(t, strings.Replace(layout, "/tank/guests/", "/tank/data/guests/", 1))
	f.d.disk = file
	l := migration.Ledger{Dir: filepath.Join(f.a.Pool, "data", "authority"), Node: node}
	must(t, os.Mkdir(l.Dir, 0700))
	a := f.a
	a.Pool = "/mnt/tank"
	g := LaunchGuest{uuid.NewString(), a, f.read(t)}
	guard, err := g.Registration.Guard(l, g.Workload, g.Registration)
	must(t, err)
	must(t, guard.Adopt())
	set, err := NewLaunchSet(migration.Ledger{Dir: "/mnt/tank/data/authority", Node: l.Node}, []LaunchGuest{g}, a.RuntimeUID, 61002)
	must(t, err)
	b := &bootFixture{f: f, l: l, g: g, set: set, guard: guard, process: launchProcess{uuid.NewString(), 47, 99, "/usr/sbin/libvirtd"}}
	run := testutil.TempDir(t)
	must(t, os.Chmod(run, 0700))
	b.host = launchHost{system: f.s, boot: b.process.Boot, runDir: run, pools: filepath.Dir(f.a.Pool),
		caller: func() (launchProcess, error) { return b.process, nil },
		inspect: func(d Definition, observed Approval) (Registration, error) {
			if observed != a || !d.approved(a) {
				return Registration{}, ErrLaunch
			}
			d.disk = f.d.disk
			return d.inspect(f.a, f.s)
		}}
	return b
}
func (b *bootFixture) file() string { return filepath.Join(b.host.runDir, catalogName) }
func (b *bootFixture) call(op string) error {
	xml := strings.Replace(callbackXML(op == "start"), "/tank/guests/", "/tank/data/guests/", 1)
	xml = strings.ReplaceAll(xml, "+61001:", fmt.Sprintf("+%d:", b.g.Approval.RuntimeUID))
	return b.host.launch(event(op), strings.NewReader(xml))
}
func (b *bootFixture) catalog(t *testing.T) catalog {
	t.Helper()
	raw, err := os.ReadFile(b.file())
	must(t, err)
	c, err := decodeCatalog(raw, b.host.boot)
	must(t, err)
	return c
}

func TestBootCatalogAcrossFreshLaunchHelpers(t *testing.T) {
	for _, protected := range []bool{false, true} {
		b := newBoot(t, protected)
		if b.call("prepare") != ErrLaunch {
			t.Fatal("missing boot file")
		}
		must(t, b.host.publish(b.set))
		must(t, b.host.publish(b.set))
		c := b.catalog(t)
		if c.Node != b.l.Node || c.Boot != b.process.Boot || len(c.Guests) != 1 || c.Guests[0].Workload != b.g.Workload || (c.Protection != "") != protected {
			t.Fatal("wrong scope")
		}
		if strings.Contains(fmt.Sprintf("%v %#v", c, c.Guests[0]), b.g.Workload) {
			t.Fatal("private catalog in diagnostic")
		}
		must(t, b.call("prepare"))
		if b.host.publish(b.set) != ErrLaunch {
			t.Fatal("published across a pending start")
		}
		oldBoot := b.process.Boot
		b.process.Boot = uuid.NewString()
		b.host.boot = b.process.Boot
		if b.call("start") != ErrLaunch || b.host.publish(b.set) != ErrLaunch {
			t.Fatal("admitted across reboot")
		}
		b.host.boot, b.process.Boot = oldBoot, oldBoot
		must(t, b.call("start"))
		if b.call("start") != ErrLaunch || b.call("prepare") != ErrLaunch {
			t.Fatal("repeated start")
		}
		r, err := b.guard.Outstanding()
		must(t, err)
		if r == (migration.VMRun{}) {
			t.Fatal("no persistent reservation")
		}
		watch, err := b.guard.WatchNative(b.process.binding("7", 61002))
		must(t, err)
		must(t, watch.RecordExit(func() error { return nil }))
		r, err = b.guard.Outstanding()
		must(t, err)
		must(t, b.guard.FinishRun(r, func(migration.VMRun) error { return nil }))
		must(t, b.call("prepare"))
	}
}

func TestCatalogStrictEncodingAndIdentity(t *testing.T) {
	b := newBoot(t, false)
	must(t, b.host.publish(b.set))
	c := b.catalog(t)
	raw, err := c.encode()
	must(t, err)
	for i := range raw {
		raw[i] ^= 1
		if _, err := decodeCatalog(raw, c.Boot); err != ErrLaunch {
			t.Fatal("damaged catalog", i)
		}
		raw[i] ^= 1
	}
	for _, bad := range [][]byte{nil, raw[:32], append(bytes.Clone(raw), 0), make([]byte, catalogLimit+1)} {
		if _, err := decodeCatalog(bad, c.Boot); err != ErrLaunch {
			t.Fatal("bad length")
		}
	}
	payload, _ := json.Marshal(c)
	for _, extra := range []string{`"Version":1,`, `"Unknown":"value",`, " "} {
		alt := append([]byte("{"+extra), payload[1:]...)
		sum := sha256.Sum256(alt)
		if _, err := decodeCatalog(append(alt, sum[:]...), c.Boot); err != ErrLaunch {
			t.Fatal("noncanonical catalog")
		}
	}
	for i, edit := range []func(*catalog){
		func(c *catalog) { c.Version++ }, func(c *catalog) { c.Node = "node" }, func(c *catalog) { c.Boot = "" }, func(c *catalog) { c.Anchor = "../other" },
		func(c *catalog) { c.Pool = "a/b" }, func(c *catalog) { c.Anchor = "docker" }, func(c *catalog) { c.Authority = "" },
		func(c *catalog) { c.RuntimeUID = 0 }, func(c *catalog) { c.RuntimeGID = 65535 }, func(c *catalog) { c.PoolUID = 7 }, func(c *catalog) { c.Protection = c.Authority },
		func(c *catalog) { c.Guests = nil }, func(c *catalog) { c.Guests[0].Disk = "../guest.raw" }, func(c *catalog) { c.Guests[0].Bytes++ },
		func(c *catalog) { c.Guests[0].Binding = strings.Repeat("a", 1024) }, func(c *catalog) { c.Guests[0].Workload = "invalid" },
		func(c *catalog) { c.Guests = append(c.Guests, c.Guests[0]) },
	} {
		candidate := b.catalog(t)
		edit(&candidate)
		if _, err := candidate.encode(); err != ErrLaunch {
			t.Fatal("invalid catalog", i)
		}
	}
}

func TestCatalogRefusesStorageAndFileSubstitution(t *testing.T) {
	for name, edit := range map[string]func(*testing.T, *bootFixture){
		"missing": func(t *testing.T, b *bootFixture) { must(t, os.Rename(b.file(), b.file()+".away")) },
		"exposed": func(t *testing.T, b *bootFixture) { must(t, os.Chmod(b.file(), 0644)) },
		"parent":  func(t *testing.T, b *bootFixture) { must(t, os.Chmod(b.host.runDir, 0755)) },
		"link":    func(t *testing.T, b *bootFixture) { must(t, os.Link(b.file(), b.file()+".alias")) },
		"symlink": func(t *testing.T, b *bootFixture) {
			must(t, os.Rename(b.file(), b.file()+".away"))
			must(t, os.Symlink(b.file()+".away", b.file()))
		},
		"fifo": func(t *testing.T, b *bootFixture) {
			must(t, os.Rename(b.file(), b.file()+".away"))
			must(t, unix.Mkfifo(b.file(), 0600))
		},
		"ledger": func(t *testing.T, b *bootFixture) {
			old := b.l.Dir + ".old"
			must(t, os.Rename(b.l.Dir, old))
			must(t, os.Mkdir(b.l.Dir, 0700))
			for _, ext := range []string{".lock", ".json"} {
				file := b.g.Workload + ext
				data, err := os.ReadFile(filepath.Join(old, file))
				must(t, err)
				must(t, os.WriteFile(filepath.Join(b.l.Dir, file), data, 0600))
			}
		},
		"authority-mode": func(t *testing.T, b *bootFixture) { must(t, os.Chmod(b.l.Dir, 0711)) },
		"lost-mount":     func(t *testing.T, b *bootFixture) { must(t, os.WriteFile(b.f.s.mountinfo, nil, 0600)) },
		"relabelled-mount": func(t *testing.T, b *bootFixture) {
			must(t, os.WriteFile(b.f.s.mountinfo, []byte(strings.Replace(b.f.table, "1:1", "1:2", 1)), 0600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBoot(t, false)
			must(t, b.host.publish(b.set))
			edit(t, b)
			if b.call("prepare") != ErrLaunch {
				t.Fatal("unverified boot state")
			}
		})
	}
}

func TestCatalogNoReplacementAndNoWaiting(t *testing.T) {
	b := newBoot(t, false)
	must(t, b.host.publish(b.set))
	original, err := os.ReadFile(b.file())
	must(t, err)
	dir, err := b.host.directory(true)
	must(t, err)
	if b.call("prepare") != ErrLaunch || b.host.publish(b.set) != ErrLaunch {
		dir.Close()
		t.Fatal("concurrent catalog change")
	}
	must(t, dir.Close())
	delete(b.set.guests, b.g.Approval.Name)
	g := b.g
	g.Approval.RelativeDisk = "data/guests/orbit/other.raw"
	b.set.guests[g.Approval.Name] = g
	if b.host.publish(b.set) != ErrLaunch {
		t.Fatal("replaced catalog")
	}
	data, err := os.ReadFile(b.file())
	must(t, err)
	if !bytes.Equal(data, original) {
		t.Fatal("catalog overwritten")
	}
	must(t, b.call("prepare"))
}
