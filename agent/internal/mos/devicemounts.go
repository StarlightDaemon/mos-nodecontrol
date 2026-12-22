package mos

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DeviceMounts reads the current mount namespace. For each requested
// device, map its visible mount points to their roots in that filesystem.
// Use this only for local comparisons. Never send the paths to a peer.
func DeviceMounts(path string, devices ...string) (map[string]map[string]string, error) {
	return deviceMounts(path, nil, devices...)
}

func deviceMounts(path string, reject func(string) bool, devices ...string) (map[string]map[string]string, error) {
	const limit = 4 << 20
	errTable := errors.New("cannot verify the local device mount list")
	if len(devices) == 0 || len(devices) > 2 {
		return nil, errTable
	}
	out := make(map[string]map[string]string)
	for _, dev := range devices {
		if !mountDevice(dev) || out[dev] != nil {
			return nil, errTable
		}
		out[dev] = make(map[string]string)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errTable
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(raw) == 0 || len(raw) > limit || raw[len(raw)-1] != '\n' ||
		bytes.IndexByte(raw, 0) >= 0 || bytes.Count(raw, []byte{'\n'}) > 32768 {
		return nil, errTable
	}
	ids := make(map[string]bool)
	targets := make(map[string]int)
	root := false
	for _, line := range strings.Split(string(raw[:len(raw)-1]), "\n") {
		left, right, ok := strings.Cut(line, " - ")
		fields := MountInfoFields(left)
		if !ok || len(fields) < 6 || len(MountInfoFields(right)) < 3 || ids[fields[0]] || !mountDevice(fields[2]) {
			return nil, errTable
		}
		if id, err := strconv.ParseUint(fields[0], 10, 64); err != nil || id == 0 || strconv.FormatUint(id, 10) != fields[0] {
			return nil, errTable
		}
		ids[fields[0]] = true
		if fields[4] == "/" {
			root = true
		}
		target := unescape(fields[4])
		if reject != nil && reject(target) {
			return nil, errTable
		}
		targets[target]++
		paths := out[fields[2]]
		if paths == nil {
			continue
		}
		source := unescape(fields[3])
		if !filepath.IsAbs(source) || filepath.Clean(source) != source || !filepath.IsAbs(target) || filepath.Clean(target) != target ||
			strings.ContainsRune(source, 0) || strings.ContainsRune(target, 0) || paths[target] != "" || len(paths) >= 4096 {
			return nil, errTable
		}
		paths[target] = source
	}
	if !root {
		return nil, errTable
	}
	// A later mount can hide a selected path even if the underlying
	// filesystem is still listed. Never count it as an ordinary mount.
	for _, paths := range out {
		for target := range paths {
			if targets[target] != 1 {
				return nil, errTable
			}
		}
	}
	return out, nil
}

func mountDevice(s string) bool {
	a, b, ok := strings.Cut(s, ":")
	if !ok {
		return false
	}
	for _, x := range []string{a, b} {
		n, err := strconv.ParseUint(x, 10, 32)
		if err != nil || strconv.FormatUint(n, 10) != x {
			return false
		}
	}
	return true
}
