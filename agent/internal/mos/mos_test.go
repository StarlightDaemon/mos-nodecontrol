package mos

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/testutil"
)

func TestReadRelease(t *testing.T) {
	cases := []struct {
		name, body, want string
		wantErr          error
	}{
		{"nested", `{"mos": {"version": "0.6.3", "channel": "stable"}}`, "0.6.3-stable", nil},
		{"flat", `{"version": "0.6.3", "channel": "stable"}`, "0.6.3-stable", nil},
		{"0.6.4 shape with extra fields", `{"mos": {"version": "0.6.4", "build": "20261205-0830", "recommended_kernel": "6.18.66-mos", "channel": "stable", "frontend": "0.1.350", "api": "20261204-2111", "security_notice": ""}, "base": []}`, "0.6.4-stable", nil},
		{"channel suffix dropped", `{"mos": {"version": "0.7.0", "channel": "alpha.4"}}`, "0.7.0-alpha", nil},
		{"no channel", `{"mos": {"version": "0.6.3"}}`, "0.6.3", nil},
		{"channel already in version", `{"version": "0.6.3-stable", "channel": "stable"}`, "0.6.3-stable", nil},
		{"no version", `{"mos": {"channel": "stable"}}`, "", ErrNoVersion},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(testutil.TempDir(t), "rel.json")
			testutil.WriteFile(t, p, tc.body)
			got, err := ReadRelease(p)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReadReleaseErrors(t *testing.T) {
	dir := testutil.TempDir(t)
	if _, err := ReadRelease(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing file accepted")
	}
	p := filepath.Join(dir, "bad.json")
	testutil.WriteFile(t, p, "{")
	if _, err := ReadRelease(p); err == nil {
		t.Error("malformed JSON accepted")
	}
}

func TestCompatible(t *testing.T) {
	for _, v := range []string{"0.6.3-stable", "0.6.4-stable"} {
		if !Compatible(v) {
			t.Errorf("%q must be compatible", v)
		}
	}
	for _, v := range []string{"0.6.3", "0.6.4", "0.6.5-stable", "0.6.3-beta", "0.6.4-beta", "0.6.2-stable", "0.6.3-stable 0.6.4-stable", ""} {
		if Compatible(v) {
			t.Errorf("%q must not be compatible", v)
		}
	}
}

const mountinfo = `22 28 0:21 / /proc rw,nosuid shared:13 - proc proc rw
28 1 0:25 / / rw,relatime shared:1 - rootfs rootfs rw
91 28 8:17 / /mnt/tank rw,relatime shared:50 - ext4 /dev/sdb1 rw
92 28 8:33 / /mnt/with\040space rw,relatime shared:51 - ext4 /dev/sdc1 rw
`

func TestIsMountPoint(t *testing.T) {
	p := filepath.Join(testutil.TempDir(t), "mountinfo")
	testutil.WriteFile(t, p, mountinfo)
	cases := map[string]bool{
		"/mnt/tank":       true,
		"/mnt/tank/":      true,
		"/mnt/with space": true,
		"/mnt/other":      false,
		"/mnt":            false, // a directory that is not itself a mount
		"/mnt/tank/sub":   false,
	}
	for target, want := range cases {
		got, err := IsMountPoint(p, target)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("IsMountPoint(%q) = %v, want %v", target, got, want)
		}
	}
	if _, err := IsMountPoint(filepath.Join(filepath.Dir(p), "nope"), "/mnt/tank"); err == nil {
		t.Error("missing mountinfo must be an error, not 'not mounted'")
	}
}

func TestSupported(t *testing.T) {
	if got := Supported(); got != "0.6.3-stable 0.6.4-stable" {
		t.Errorf("Supported() = %q", got)
	}
}
