package mos

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func TestBindStoragePinned(t *testing.T) {
	table, pool := poolWithMount(t)
	info, err := os.Stat(pool)
	if err != nil {
		t.Fatal(err)
	}
	dev := deviceNumber(info.Sys().(*syscall.Stat_t).Dev)
	raw, err := os.ReadFile(table)
	if err != nil {
		t.Fatal(err)
	}
	const root = "9999001 0 0:9090 / / rw - tmpfs none rw\n"
	baseline := root + strings.Replace(string(raw), "1:1", dev, 1)
	testutil.WriteFile(t, table, baseline)
	a, b := filepath.Join(pool, "app", "private-marker"), filepath.Join(pool, "app", "second")
	for _, path := range []string{a, b, filepath.Join(a, "sub"), filepath.Join(pool, ".mos-nodecontrol", "state")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(pool, "app", "link")
	if os.Symlink(a, alias) != nil {
		t.Fatal("link")
	}
	p := layerProbe{testLayer, goodStatus}
	paths := []string{a, b}
	inspect := func() BindStorage { return p.binds(t.Context(), table, pool, paths) }
	original := inspect()
	if original.Protection() != ActiveLUKS2 || inspect() != original {
		t.Fatal("encrypted backing")
	}
	data, err := json.Marshal(original)
	if err != nil || string(data) != "{}" || strings.Contains(fmt.Sprintf("%v %#v", original, original), "private") {
		t.Fatal("local information leaked")
	}
	for _, selected := range [][]string{nil, {pool}, {filepath.Dir(a)}, {a, a}, {a, filepath.Join(a, "sub")}, {alias}, {a + "/../second"}, {b + "-unknown"}, {filepath.Join(pool, ".mos-nodecontrol", "state")}} {
		if p.binds(t.Context(), table, pool, selected).Protection() != UnknownProtection {
			t.Fatal("invalid bind accepted")
		}
	}
	extra := func(device, root, target string) string {
		return baseline + "9999002 1 " + device + " " + root + " " + target + " rw - ext4 test rw\n"
	}
	for _, tc := range []struct {
		name, record string
		ok           bool
	}{
		{"ancestor-alias", extra(dev, "/app", "/other"), false},
		{"same-alias", extra(dev, "/app/private-marker", "/other"), false},
		{"descendant-alias", extra(dev, "/app/second/data", "/other"), false},
		{"device-alias", extra(dev, "/", "/other"), false},
		{"sibling", extra(dev, "/app/private-marker-other", "/other"), true},
		{"unknown-device", extra("8:222", "/", a+"/sub"), false},
		{"space-in-root", extra("8:222", "/other\u00a0/unrelated", a+"/sub"), false},
		{"space-in-sibling", extra(dev, "/app/second\u00a0data", "/other"), true},
		{"new-parent", extra("8:222", "/", filepath.Dir(b)), false},
		{"new-root", extra("8:222", "/", pool), false},
		{"unrelated", extra("8:222", "/", b+"-other"), true},
		{"bad-table", baseline + "broken\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testutil.WriteFile(t, table, tc.record)
			if (inspect() == original) != tc.ok {
				t.Fatal("wrong mount classification")
			}
		})
	}
	testutil.WriteFile(t, table, baseline)
	p.layer = func(dev string) blockLayer { return blockLayer{device: dev, direct: true, sectors: "4096"} }
	if inspect().Protection() != DirectDevice || inspect() == original {
		t.Fatal("changed protection missed")
	}
	p.layer = testLayer
	replaced := false
	p.status = func(ctx context.Context, tool, name string) string {
		if !replaced {
			replaced = true
			if os.Rename(b, b+".old") != nil || os.Mkdir(b, 0700) != nil {
				t.Fatal("replacing test path")
			}
		}
		return goodStatus(ctx, tool, name)
	}
	if inspect().Protection() != UnknownProtection || !replaced {
		t.Fatal("replacement during inspection")
	}
	p.status = goodStatus
	if inspect() == original || inspect().Protection() != ActiveLUKS2 {
		t.Fatal("new inode missed")
	}
	p.status = func(ctx context.Context, tool, name string) string {
		testutil.WriteFile(t, table, extra("8:222", "/", a+"/new"))
		return goodStatus(ctx, tool, name)
	}
	if inspect().Protection() != UnknownProtection {
		t.Fatal("nested mount appeared during inspection")
	}
}
