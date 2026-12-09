package storage

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Where MOS's smartd keeps its state (mos-api src/services/smart.service.js,
// SMARTD_STATE_DIR; smartd is started with "-s" into this folder).
const smartDir = "var/lib/smartmontools"

var (
	stateName = regexp.MustCompile(`^smartd\.(.+)\.(ata|nvme|scsi)\.state$`)
	kernel    = regexp.MustCompile(`^[a-z][a-z0-9]{1,15}$`)
	poolName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
)

// readSMART reads every smartd state file. found is false when the folder
// holds none (smartd not running, or no disk it can watch).
func readSMART(root string) ([]Disk, bool) {
	entries, err := os.ReadDir(filepath.Join(root, smartDir))
	if err != nil {
		return []Disk{}, false
	}
	ids := byID(root)
	disks := []Disk{}
	found := false
	for _, e := range entries {
		m := stateName.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		found = true
		if len(disks) >= MaxDisks {
			break
		}
		// The serial inside the name is used only to find the kernel name,
		// and is never kept.
		name, model := ids.find(m[1])
		d := Disk{Name: name, Model: printable(strings.ReplaceAll(model, "_", " "), 64), Type: m[2]}
		path := filepath.Join(root, smartDir, e.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		d.Updated = info.ModTime().Unix()
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		parseState(io.LimitReader(f, 64<<10), &d)
		f.Close()
		disks = append(disks, d)
	}
	sort.Slice(disks, func(i, j int) bool {
		if disks[i].Name != disks[j].Name {
			return disks[i].Name < disks[j].Name
		}
		return disks[i].Model < disks[j].Model
	})
	return disks, found
}

// parseState reads smartd's "key = value" lines: the ATA attribute table
// (ata-smart-attribute.N.id, .raw) and the ATA error count.
func parseState(r io.Reader, d *Disk) {
	ids := map[string]uint64{}
	raws := map[string]uint64{}
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 0, 512), 4096)
	for s.Scan() {
		line := bytes.TrimSpace(s.Bytes())
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		key, value, ok := bytes.Cut(line, []byte("="))
		if !ok {
			continue
		}
		k, v := string(bytes.TrimSpace(key)), string(bytes.TrimSpace(value))
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			continue
		}
		switch {
		case k == "ata-error-count":
			d.ErrorLog = &n
		case strings.HasPrefix(k, "ata-smart-attribute."):
			rest := strings.TrimPrefix(k, "ata-smart-attribute.")
			idx, field, ok := strings.Cut(rest, ".")
			if !ok {
				continue
			}
			switch field {
			case "id":
				ids[idx] = n
			case "raw":
				raws[idx] = n
			}
		}
	}
	attr := map[uint64]uint64{}
	for idx, id := range ids {
		if raw, ok := raws[idx]; ok {
			attr[id] = raw
		}
	}
	count := func(id uint64) *uint64 {
		if v, ok := attr[id]; ok {
			v &= 0xFFFFFFFFFFFF // 48-bit raw value
			return &v
		}
		return nil
	}
	d.Reallocated, d.Pending, d.Uncorrectable = count(5), count(197), count(198)
	d.Reported, d.CRCErrors = count(187), count(199)
	if v, ok := attr[9]; ok {
		h := v & 0xFFFFFFFF
		d.PowerOnHours = &h
	}
	for _, id := range []uint64{194, 190} {
		if v, ok := attr[id]; ok {
			if t := int(v & 0xFF); t > 0 && t < 150 {
				d.TempC = &t
				break
			}
		}
	}
	for _, c := range []*uint64{d.Reallocated, d.Pending, d.Uncorrectable, d.Reported} {
		if c != nil && *c > 0 {
			d.Attention = true
		}
	}
}

// links maps the names in /dev/disk/by-id to kernel disk names.
type links map[string]string

func byID(root string) links {
	out := links{}
	dir := filepath.Join(root, "dev/disk/by-id")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), "-part") || e.Type()&os.ModeSymlink == 0 {
			continue
		}
		target, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if name := filepath.Base(target); kernel.MatchString(name) {
			out[e.Name()] = name
		}
	}
	return out
}

// find returns the kernel name and the model of the disk smartd calls id.
// smartd names a disk "<model>-<serial>" with every other character that is
// not a letter or digit written as an underscore; MOS splits the name at its
// last hyphen the same way (mos-api src/services/smart.service.js L717 to
// L729). udev names it "<bus>-<model>_<serial>" with spaces as underscores
// but hyphens kept. So both sides are compared with every character that is
// not a letter or digit made an underscore. Without a model match, a single
// link with the same serial is taken. The model is what smartd wrote.
func (l links) find(id string) (name, model string) {
	model, serial := id, ""
	if cut := strings.LastIndexByte(id, '-'); cut > 0 {
		model, serial = id[:cut], id[cut+1:]
	}
	if serial == "" {
		return "", model
	}
	wantModel, wantSerial := plain(model), plain(serial)
	match := ""
	for link, kname := range l {
		_, rest, ok := strings.Cut(link, "-")
		cut := strings.LastIndexByte(rest, '_')
		if !ok || cut <= 0 || cut == len(rest)-1 {
			continue
		}
		m, sn := plain(rest[:cut]), plain(rest[cut+1:])
		if sn != wantSerial {
			continue
		}
		if m == wantModel {
			return kname, model
		}
		if len(sn) >= 4 {
			if match != "" && match != kname {
				match = "-" // two disks claim it: name neither
			} else if match == "" {
				match = kname
			}
		}
	}
	if match == "-" {
		match = ""
	}
	return match, model
}

// plain writes every character that is not an ASCII letter or digit as an
// underscore, as smartd does in its file names.
func plain(s string) string {
	b := []byte(s)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			b[i] = '_'
		}
	}
	return string(b)
}

// printable keeps letters, digits and ordinary punctuation, at most n bytes.
func printable(s string, n int) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r < 0x7f {
			b.WriteRune(r)
		}
		if b.Len() >= n {
			break
		}
	}
	return strings.TrimSpace(b.String())
}
