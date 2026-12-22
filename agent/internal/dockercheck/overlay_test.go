package dockercheck

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
	"golang.org/x/sys/unix"
)

func checked(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type layerFixture struct {
	store                    overlayStore
	paths                    overlayPaths
	upper, init, base, point string
}

func newLayers(t *testing.T) layerFixture {
	t.Helper()
	root := testutil.TempDir(t)
	dir := func(id string) string {
		path := filepath.Join(root, "overlay2", id, "diff")
		checked(t, os.MkdirAll(path, 0755))
		return path
	}
	label := strings.Repeat("3", 64)
	upper, init, base := dir(label), dir(label+"-init"), dir(strings.Repeat("4", 64))
	point := filepath.Join(upper, "data")
	checked(t, os.Mkdir(point, 0755))
	checked(t, os.Chmod(point, 0755))
	// Exercise the same list and length checks without elevated privileges.
	s := overlayStore{root: root, marker: "user.fixture.uuid", uid: uint32(os.Geteuid()), gid: uint32(os.Getegid())}
	checked(t, unix.Setxattr(upper, s.marker, make([]byte, 16), 0))
	return layerFixture{s, overlayPaths{upper, init + ":" + base}, upper, init, base, point}
}

func (x layerFixture) sample(t *testing.T, readonly bool, driver string) *example {
	t.Helper()
	c := sampleWithLayers(t, readonly, map[string]any{"Name": driver, "Data": map[string]string{
		"UpperDir": x.paths.Upper, "LowerDir": x.paths.Lower, "MergedDir": "private-merged", "WorkDir": "private-work",
	}})
	if strings.Contains(c.actual, "private-work") || strings.Contains(c.actual, "private-merged") {
		t.Fatal("unrelated driver fields")
	}
	c.changes = "A /data"
	return c
}

func (x layerFixture) check(t *testing.T, c *example, want string) {
	t.Helper()
	got, err := c.p.compare(t.Context(), "sample", x.store)
	checked(t, err)
	data, err := json.Marshal(got)
	checked(t, err)
	for _, private := range []string{x.store.root, "/data", "private-marker", c.id, c.ref, strings.Repeat("3", 64)} {
		if strings.Contains(string(data), private) {
			t.Fatal("private result")
		}
	}
	var layer, start string
	for _, f := range got.Checks {
		switch f.Subject {
		case "Writable layer":
			layer = f.Status
		case "Start protection":
			start = f.Status
		}
	}
	if layer != want || start != "blocked" {
		t.Fatalf("layer %s, start %s", layer, start)
	}
}

func TestDockerOverlayVerifiesOnlyEmptyDestinations(t *testing.T) {
	x := newLayers(t)
	c := x.sample(t, true, "overlay2")
	x.check(t, c, "observed")
	if c.calls["diff"] != 2 || c.calls["target"] != 2 {
		t.Fatal("not independently rechecked")
	}
	if strings.Contains(fmt.Sprintf("%#v", x.paths), x.upper) {
		t.Fatal("exposed backing path")
	}
	x.check(t, x.sample(t, false, "overlay2"), "blocked")
	x.check(t, x.sample(t, true, "overlayfs"), "blocked")
	for _, name := range []string{"running", "restart", "wrong source", "partial mount set", "changed entry", "no driver", "private layer alias"} {
		t.Run(name, func(t *testing.T) {
			c := x.sample(t, true, "overlay2")
			switch name {
			case "running":
				c.actual = strings.Replace(c.actual, "exited", "running", 1)
			case "restart":
				c.actual = strings.Replace(c.actual, `"no"`, `"always"`, 1)
			case "wrong source":
				c.saved = strings.Replace(c.saved, "private-marker", "other", 1)
			case "partial mount set":
				c.changes += "\nA /other"
			case "changed entry":
				c.changes = "C /data"
			case "no driver":
				c = sampleWithLayers(t, true, nil)
				c.changes = "A /data"
			case "private layer alias":
				c.actual = strings.Replace(c.actual, x.upper, x.upper+"/../diff", 1)
			}
			x.check(t, c, "blocked")
		})
	}
}

func TestDockerOverlayRejectsHiddenState(t *testing.T) {
	for _, kind := range []string{"file", "link", "symlink parent", "missing", "extra", "nested", "mount attribute", "upper attribute",
		"missing marker", "wrong size", "user namespace", "marker on leaf", "long list",
		"writable", "alias", "fifo", "layer from another engine", "duplicate", "init", "image entry", "image link", "missing image", "nonstandard mode", "wrong uid", "oversized"} {
		t.Run(kind, func(t *testing.T) {
			x := newLayers(t)
			save := func(path string) { checked(t, os.Rename(path, path+".retained")) }
			switch kind {
			case "file":
				checked(t, os.WriteFile(filepath.Join(x.point, "private-marker"), nil, 0600))
			case "link":
				checked(t, os.Symlink("missing", filepath.Join(x.point, "link")))
			case "symlink parent":
				save(x.upper)
				checked(t, os.Symlink(x.upper+".retained", x.upper))
			case "missing":
				save(x.point)
			case "extra":
				checked(t, os.WriteFile(filepath.Join(x.upper, "other"), nil, 0600))
			case "nested":
				checked(t, os.Mkdir(filepath.Join(x.point, "folder"), 0700))
			case "upper attribute":
				checked(t, unix.Setxattr(x.upper, "user.opaque", []byte("y"), 0))
			case "mount attribute":
				checked(t, unix.Setxattr(x.point, "user.private", nil, 0))
			case "missing marker":
				checked(t, unix.Removexattr(x.upper, x.store.marker))
			case "wrong size":
				checked(t, unix.Setxattr(x.upper, x.store.marker, make([]byte, 17), 0))
			case "user namespace":
				x.store.marker = "trusted.overlay.uuid"
			case "marker on leaf":
				checked(t, unix.Setxattr(x.point, x.store.marker, make([]byte, 16), 0))
			case "long list":
				checked(t, unix.Setxattr(x.upper, "user."+strings.Repeat("x", 132), nil, 0))
			case "writable":
				checked(t, os.Chmod(filepath.Dir(x.init), 0777))
			case "alias":
				retained := filepath.Join(x.store.root, "kept")
				checked(t, os.Rename(x.point, retained))
				checked(t, os.Symlink(retained, x.point))
			case "fifo":
				checked(t, unix.Mkfifo(filepath.Join(x.point, "pipe"), 0600))
			case "layer from another engine":
				x.paths.Upper = newLayers(t).upper
			case "duplicate":
				x.paths.Lower += ":" + x.base
			case "init":
				x.paths.Lower = x.base + ":" + x.init
			case "image entry":
				checked(t, os.Mkdir(filepath.Join(x.base, "data"), 0755))
			case "image link":
				checked(t, os.Symlink("missing", filepath.Join(x.init, "data")))
			case "missing image":
				save(x.base)
			case "nonstandard mode":
				checked(t, os.Chmod(x.point, 0700))
			case "wrong uid":
				x.store.uid++
			case "oversized":
				x.paths.Lower = strings.Repeat(x.paths.Lower, 200)
			}
			x.check(t, x.sample(t, true, "overlay2"), "blocked")
		})
	}
}

func TestDockerOverlayRequiresFreshEvidence(t *testing.T) {
	for _, kind := range []string{"changed diff", "replaced directory", "new lower entry", "updated paths", "lost driver"} {
		t.Run(kind, func(t *testing.T) {
			x := newLayers(t)
			c := x.sample(t, true, "overlay2")
			run := c.p.Run
			c.p.Run = func(ctx context.Context, args ...string) (string, error) {
				if args[3] == "diff" && c.calls["diff"] == 1 {
					switch kind {
					case "changed diff":
						c.changes = ""
					case "replaced directory":
						checked(t, os.Rename(x.point, filepath.Join(x.store.root, "retained")))
						checked(t, os.Mkdir(x.point, 0755))
						checked(t, os.Chmod(x.point, 0755))
					case "new lower entry":
						checked(t, os.Mkdir(filepath.Join(x.init, "data"), 0700))
					case "updated paths":
						c.actual = strings.Replace(c.actual, x.base, x.upper, 1)
					case "lost driver":
						c.actual = x.sample(t, false, "overlay2").actual
					}
				}
				return run(ctx, args...)
			}
			got, err := c.p.compare(t.Context(), "sample", x.store)
			if err != ErrUnavailable || !reflect.DeepEqual(got, Report{}) {
				t.Fatal("retained stale evidence", err)
			}
		})
	}
}

func TestDockerOverlayChangeListing(t *testing.T) {
	for _, kind := range []string{"transient merge", "transient pair", "active merge", "active init", "link", "permissions", "upper", "lower", "mount", "image parent", "after listing", "late init"} {
		t.Run(kind, func(t *testing.T) {
			x := newLayers(t)
			c := x.sample(t, true, "overlay2")
			run := c.p.Run
			parent := filepath.Dir(x.upper)
			transient := func(folder string) {
				dir := filepath.Join(folder, "merged")
				checked(t, os.Mkdir(dir, 0700))
				checked(t, os.Remove(dir))
			}
			c.p.Run = func(ctx context.Context, args ...string) (string, error) {
				if args[3] == "diff" && c.calls["diff"] == 1 {
					time.Sleep(10 * time.Millisecond) // advance the filesystem clock tick
					switch kind {
					case "transient merge":
						transient(parent)
					case "transient pair":
						transient(parent)
						transient(filepath.Dir(x.init))
					case "image parent":
						transient(filepath.Dir(x.base))
					case "active init":
						checked(t, os.Mkdir(filepath.Join(filepath.Dir(x.init), "merged"), 0700))
					case "active merge":
						checked(t, os.Mkdir(filepath.Join(parent, "merged"), 0700))
					case "link":
						checked(t, os.Mkdir(filepath.Join(parent, "unexpected"), 0700))
					case "permissions":
						checked(t, os.Chmod(parent, 0710))
					case "upper", "lower", "mount":
						dir := map[string]string{"upper": x.upper, "lower": x.init, "mount": x.point}[kind]
						checked(t, os.Chmod(dir, 0700))
						checked(t, os.Chmod(dir, 0755))
					}
				}
				if (kind == "after listing" || kind == "late init") && args[len(args)-1] == "sample" && c.calls["target"] == 1 {
					time.Sleep(10 * time.Millisecond)
					if kind == "late init" {
						transient(filepath.Dir(x.init))
					} else {
						transient(parent)
					}
				}
				return run(ctx, args...)
			}
			if kind == "transient merge" || kind == "transient pair" {
				x.check(t, c, "observed")
			} else if got, err := c.p.compare(t.Context(), "sample", x.store); err != ErrUnavailable || !reflect.DeepEqual(got, Report{}) {
				t.Fatal("unexpected change accepted")
			}
		})
	}
}

func TestDockerOverlayChecksEveryBindAndEveryLayer(t *testing.T) {
	x := newLayers(t)
	c := running{Mounts: []mount{{Type: "bind", Destination: "/data"}}, Layers: &x.paths}
	diff := "A /data"
	check := func(want bool) {
		t.Helper()
		evidence := x.store.emptyMounts(t.Context(), c, diff)
		if (len(evidence) > 0) != want {
			t.Fatalf("unexpected decision for %d binds", len(c.Mounts))
		}
	}
	for i := 1; i < 8; i++ {
		target := fmt.Sprintf("/bind-%d", i)
		point := filepath.Join(x.upper, target[1:])
		checked(t, os.Mkdir(point, 0755))
		checked(t, os.Chmod(point, 0755))
		c.Mounts = append(c.Mounts, mount{Type: "bind", Destination: target})
		check(false)
		diff = "A " + target + "\n" + diff
		check(true)
	}
	old := diff
	diff += "\nA /data"
	check(false)
	diff = old
	c.Mounts = append(c.Mounts, mount{Type: "bind", Destination: "/extra"})
	checked(t, os.Mkdir(filepath.Join(x.upper, "extra"), 0755))
	checked(t, os.Chmod(filepath.Join(x.upper, "extra"), 0755))
	diff += "\nA /extra"
	check(false)
	c.Mounts = c.Mounts[:8]
	diff = old
	checked(t, os.Rename(filepath.Join(x.upper, "extra"), filepath.Join(x.store.root, "retained")))
	check(true)
	checked(t, os.WriteFile(filepath.Join(x.base, "bind-7"), nil, 0600))
	check(false)
}

func TestDockerOverlayRejectsAmbiguousDestinations(t *testing.T) {
	x := newLayers(t)
	for _, name := range []string{"/sub/path", "/data ", "/d\tata", "/.hidden", "/../data", "/data/", "/" + strings.Repeat("a", 64)} {
		c := running{Mounts: []mount{{Type: "bind", Destination: name}}, Layers: &x.paths}
		if x.store.emptyMounts(t.Context(), c, "A "+name) != nil {
			t.Fatal("accepted unsupported destination")
		}
	}
}
