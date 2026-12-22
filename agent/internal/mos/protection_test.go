package mos

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

const (
	statusDM    = "0 8192 crypt \n"
	statusCrypt = `/dev/mapper/storage-private is active and is in use.
  type:    LUKS2
  cipher:  aes-xts-plain64
  keysize: 512 bits
  key location: keyring
  device:  /dev/vde1
  sector size: 512
  offset: 32768 sectors
  size: 8192 sectors
  mode: read/write
  flags: discards
`
)

func testLayer(dev string) blockLayer {
	return blockLayer{device: dev, path: "/sys/devices/virtual/block/dm-4", mapper: "storage-private", uuid: "CRYPT-LUKS2-" + strings.Repeat("a", 32) + "-storage-private", sectors: "8192"}
}

func goodStatus(_ context.Context, tool, name string) string {
	if name != "storage-private" {
		return ""
	}
	switch tool {
	case mapStatus:
		return statusDM
	case cryptStatus:
		return statusCrypt
	}
	return ""
}

func TestProtectionNeedsOneActiveMapping(t *testing.T) {
	l := testLayer("253:4")
	if !l.active(statusDM, statusCrypt) {
		t.Fatal("valid mapping")
	}
	for _, dm := range []string{"", "0 8192 linear", "0 8192 crypt\n0 8192 crypt", "1 8192 crypt", "0 16 crypt", "0 8192 crypt other", "0 8192 crypt\x00"} {
		if l.active(dm, statusCrypt) {
			t.Fatal("accepted partial table")
		}
	}
	for _, bad := range []string{"", "inactive", statusCrypt + "  mode: read/write\n", statusCrypt + "  other: value\n",
		strings.Replace(statusCrypt, "storage-private", "different", 1),
		strings.Replace(statusCrypt, "aes-xts-plain64", "cipher_null", 1),
		strings.Replace(statusCrypt, "LUKS2", "PLAIN", 1),
		strings.Replace(statusCrypt, "is active and is in use.", "is inactive.", 1),
		strings.Replace(statusCrypt, "8192", "8193", 1), strings.Replace(statusCrypt, "512 bits", "0 bits", 1),
		strings.Replace(statusCrypt, "read/write", "read only", 1),
	} {
		if l.active(statusDM, bad) {
			t.Fatal("accepted uncertain status")
		}
	}
	for _, edit := range []func(*blockLayer){
		func(l *blockLayer) { l.uuid = "CRYPT-PLAIN-storage-private" },
		func(l *blockLayer) { l.mapper = "--unsafe" },
		func(l *blockLayer) { l.mapper = "../path" },
		func(l *blockLayer) { l.path = "/sys/vda1" },
		func(l *blockLayer) { l.direct = true },
		func(l *blockLayer) { l.uuid = strings.Replace(l.uuid, "private", "other", 1) },
		func(l *blockLayer) { l.sectors = "0" },
	} {
		bad := l
		edit(&bad)
		p := layerProbe{layer: func(string) blockLayer { return bad }, status: func(context.Context, string, string) string { t.Fatal("queried unsafe mapping"); return "" }}
		if p.classify(t.Context(), l.device) != UnknownProtection {
			t.Fatal("accepted unsupported mapping")
		}
	}
	var buf smallStatus
	if _, err := buf.Write(make([]byte, statusLimit+1)); err != io.ErrShortBuffer || buf.buf.Len() != 0 {
		t.Fatal("unbounded output")
	}
}

func TestProtectionMappingChanges(t *testing.T) {
	const dev = "253:4"
	for _, change := range []string{"none", "device", "identity", "target", "timeout", "direct", "unreadable"} {
		t.Run(change, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := UnknownProtection
			if change == "none" {
				want = ActiveLUKS2
			}
			if change == "direct" {
				want = DirectDevice
			}
			calls := 0
			changed := false
			p := layerProbe{func(d string) blockLayer {
				l := testLayer(d)
				switch change {
				case "device":
					l.device = "253:3"
				case "identity":
					if changed {
						l.uuid = strings.Replace(l.uuid, "aa", "bc", 1)
					}
				case "direct":
					return blockLayer{device: d, sectors: "8192", direct: true}
				case "unreadable":
					return blockLayer{}
				}
				return l
			}, func(ctx context.Context, tool, name string) string {
				calls++
				if change == "timeout" {
					cancel()
				}
				if change == "target" && changed && tool == mapStatus {
					return ""
				}
				changed = true
				return goodStatus(ctx, tool, name)
			}}
			if got := p.classify(ctx, dev); got != want || change == "direct" && calls != 0 {
				t.Fatal("wrong observation", got, calls)
			}
		})
	}
}

func TestProtectionVerifiesOpenFilesystem(t *testing.T) {
	info, pool := poolWithMount(t)
	st, err := os.Stat(pool)
	if err != nil {
		t.Fatal(err)
	}
	dev := deviceNumber(st.Sys().(*syscall.Stat_t).Dev)
	original, err := os.ReadFile(info)
	if err != nil {
		t.Fatal(err)
	}
	record := strings.Replace(string(original), "1:1", dev, 1)
	testutil.WriteFile(t, info, record)
	private := filepath.Join(pool, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	p := layerProbe{testLayer, goodStatus}
	for _, path := range []string{"", pool, private} {
		if p.inspect(t.Context(), info, pool, path) != ActiveLUKS2 {
			t.Fatal("valid mount")
		}
	}
	root, err := os.Open(pool)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	child, err := os.Open(private)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	if p.pinned(t.Context(), info, pool, "", root) != ActiveLUKS2 ||
		p.pinned(t.Context(), info, pool, "", child) != UnknownProtection ||
		PinnedPoolProtection(t.Context(), info, pool, nil) != UnknownProtection {
		t.Fatal("classification must match the exact held pool")
	}
	alias := filepath.Join(pool, "alias")
	if os.Symlink(private, alias) != nil {
		t.Fatal("link")
	}
	for _, bad := range []string{alias, "./private", filepath.Dir(pool), filepath.Join(private, "missing"), pool + "/../tank/private"} {
		if p.inspect(t.Context(), info, pool, bad) != UnknownProtection {
			t.Fatal("accepted unsafe path")
		}
	}
	p.status = func(ctx context.Context, tool, name string) string {
		testutil.WriteFile(t, info, strings.Replace(record, " rw ", " ro ", 1))
		return goodStatus(ctx, tool, name)
	}
	if p.inspect(t.Context(), info, pool, private) != UnknownProtection {
		t.Fatal("accepted changed mount")
	}
	testutil.WriteFile(t, info, record)
	changed := false
	p.status = func(ctx context.Context, tool, name string) string {
		if !changed {
			changed = true
			if os.Rename(private, private+"-kept") != nil || os.Mkdir(private, 0700) != nil {
				t.Fatal("replacement")
			}
		}
		return goodStatus(ctx, tool, name)
	}
	if p.inspect(t.Context(), info, pool, private) != UnknownProtection {
		t.Fatal("accepted replaced directory")
	}
}
