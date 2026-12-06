// Package mos reads facts about the host MOS system. It only reads; nothing
// here writes to MOS-owned files.
package mos

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// supportedVersions lists every MOS version this plugin supports, as
// "<version>-<channel>". Keep it in step with nodecontrol_supported_mos in
// functions, the check in packaging/windows/install.sh.in and tools/preflight.sh.
var supportedVersions = []string{"0.6.3-stable", "0.6.4-stable"}

// Supported returns the supported MOS versions, separated by spaces.
func Supported() string { return strings.Join(supportedVersions, " ") }

// SupportedList returns a copy of the supported MOS versions.
func SupportedList() []string { return slices.Clone(supportedVersions) }

// ErrNoVersion means the release file had no usable version.
var ErrNoVersion = errors.New("no version in MOS release file")

type releaseFile struct {
	Version string `json:"version"`
	Channel string `json:"channel"`
	MOS     *struct {
		Version string `json:"version"`
		Channel string `json:"channel"`
	} `json:"mos"`
}

// ReadRelease returns the MOS version as "<version>-<channel>" (for example
// "0.6.3-stable"), read from the MOS release file. Both the nested layout
// (a "mos" object) and a flat layout are accepted, mirroring how the MOS API
// reads the same file. A channel suffix such as ".4" in "alpha.4" is dropped.
func ReadRelease(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var r releaseFile
	if err := json.Unmarshal(data, &r); err != nil {
		return "", fmt.Errorf("MOS release file %s: %w", path, err)
	}
	version, channel := r.Version, r.Channel
	if r.MOS != nil {
		version, channel = r.MOS.Version, r.MOS.Channel
	}
	if version == "" {
		return "", ErrNoVersion
	}
	channel = strings.SplitN(channel, ".", 2)[0]
	if channel != "" && !strings.HasSuffix(version, "-"+channel) {
		version += "-" + channel
	}
	return version, nil
}

// Compatible reports whether a MOS version is supported.
func Compatible(version string) bool { return slices.Contains(supportedVersions, version) }

// IsMountPoint reports whether target is a mount point according to a
// mountinfo-format file (normally /proc/self/mountinfo). A plain directory on
// the RAM-backed root filesystem is not a mount point, which is exactly the
// distinction the agent needs before it writes to a pool.
func IsMountPoint(mountInfoPath, target string) (bool, error) {
	return matchesMount(mountInfoPath, target, "", "")
}

// MatchesMount checks the kernel mount ID of an open descriptor against the live mount table.
func MatchesMount(mountInfoPath, target string, f *os.File) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", f.Fd()))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "mnt_id:" {
			matched, err := matchesMount(mountInfoPath, target, fields[1], "")
			return err == nil && matched
		}
	}
	return false
}

func IsExt4Mount(mountInfoPath, target string) (bool, error) {
	return matchesMount(mountInfoPath, target, "", "ext4")
}

func matchesMount(mountInfoPath, target, id, filesystem string) (bool, error) {
	f, err := os.Open(mountInfoPath)
	if err != nil {
		return false, err
	}
	defer f.Close()

	target = filepath.Clean(target)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 {
			continue
		}
		if filepath.Clean(unescape(fields[4])) == target && (id == "" || fields[0] == id) {
			if filesystem != "" {
				_, suffix, found := strings.Cut(sc.Text(), " - ")
				options := strings.Fields(suffix)
				if !found || len(options) == 0 || options[0] != filesystem {
					continue
				}
			}
			return true, nil
		}
	}
	return false, sc.Err()
}

// unescape decodes the octal escapes (\040 for a space and so on) that the
// kernel uses in mountinfo paths.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOct(s[i+1]) && isOct(s[i+2]) && isOct(s[i+3]) {
			b.WriteByte((s[i+1]-'0')<<6 | (s[i+2]-'0')<<3 | (s[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOct(c byte) bool { return c >= '0' && c <= '7' }
