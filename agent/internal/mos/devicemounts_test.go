package mos

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func TestDeviceMounts(t *testing.T) {
	path := filepath.Join(testutil.TempDir(t), "mountinfo")
	const root = "1 0 0:32 / / rw - tmpfs tmpfs rw\n"
	const pool = "2 1 8:17 / /mnt/example rw shared:2 - ext4 device rw\n"
	const bind = "3 1 8:17 /apps/one /srv/with\\040space ro - ext4 device rw\n"
	testutil.WriteFile(t, path, root+pool+bind)
	devs, err := DeviceMounts(path, "8:16", "8:17")
	if err != nil || devs["8:16"] == nil || len(devs["8:16"]) != 0 || len(devs["8:17"]) != 2 ||
		devs["8:17"]["/mnt/example"] != "/" || devs["8:17"]["/srv/with space"] != "/apps/one" {
		t.Fatal("missing or incorrect device mount")
	}
	for _, devices := range [][]string{nil, {"8:16", "8:16"}, {"8:16", "8:17", "8:18"}, {"8:016"}, {"-1:1"}, {"0:"}} {
		if result, err := DeviceMounts(path, devices...); err == nil || result != nil {
			t.Fatal("bad selection accepted")
		}
	}
	if _, err := DeviceMounts(path+"-missing", "8:17"); err == nil || strings.Contains(err.Error(), path) {
		t.Fatal("unreadable table or private path")
	}
	for name, contents := range map[string]string{
		"empty": "", "no-root": pool, "cut": root + strings.TrimSpace(pool), "too-large": root + strings.Repeat("x", 4<<20) + "\n",
		"bad-record": root + "malformed\n", "invalid-ID": root + strings.Replace(pool, "2 1 ", "-1 1 ", 1),
		"bad-device":      root + strings.Replace(pool, "8:17", "8:017", 1),
		"duplicate-ID":    root + pool + pool,
		"repeated-target": root + pool + strings.Replace(pool, "2 1 ", "4 1 ", 1),
		"other-device":    root + pool + "5 1 8:42 / /mnt/example ro - ext4 device ro\n",
		"bad-source":      root + strings.Replace(bind, "/apps/one", "/a/../b", 1),
		"bad-target":      root + strings.Replace(pool, "/mnt/example", "relative", 1),
		"embedded-null":   root + strings.Replace(pool, "/mnt/example", "/mnt/foo\\000bar", 1),
		"raw-null":        root + strings.Replace(pool, "/mnt/example", "/mnt/\x00bar", 1),
		"missing-type":    root + strings.Replace(pool, " - ext4 device rw", " - ext4 device", 1),
	} {
		t.Run(name, func(t *testing.T) {
			testutil.WriteFile(t, path, contents)
			result, err := DeviceMounts(path, "8:17")
			if result != nil || err == nil || strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "example") {
				t.Fatal("accepted invalid table or exposed input")
			}
		})
	}
}
