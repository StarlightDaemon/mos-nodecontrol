package hostprep

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/jsoncheck"
	"golang.org/x/sys/unix"
)

// The MOS listing route can persist configuration. Read only the existing
// index, without following links, creating files or consulting a key store.
// A synthetic system never falls through to the host's boot volume.
func (s Survey) registration() ([]byte, error) {
	if s.registry != nil {
		return s.registry()
	}
	if s.sys != "" || s.run != nil || s.network != nil || s.mount != nil {
		return nil, ErrSurvey
	}
	return readRegistration("/boot/config/pools.json", 0)
}

func readRegistration(path string, owner uint32) ([]byte, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, ErrSurvey
	}
	defer unix.Close(fd)
	var before, after unix.Stat_t
	if unix.Fstat(fd, &before) != nil || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Mode&0022 != 0 ||
		before.Nlink != 1 || before.Uid != owner || before.Size < 2 || before.Size > maxOutput {
		return nil, ErrSurvey
	}
	f, err := os.OpenFile("/proc/self/fd/"+strconv.Itoa(fd), unix.O_RDONLY|unix.O_NOATIME|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, ErrSurvey
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxOutput+1))
	if err != nil || int64(len(raw)) != before.Size || unix.Fstat(int(f.Fd()), &after) != nil ||
		after.Dev != before.Dev || after.Ino != before.Ino || after.Size != before.Size ||
		after.Ctim != before.Ctim || after.Mtim != before.Mtim {
		return nil, ErrSurvey
	}
	return raw, nil
}

type fields map[string]json.RawMessage

func (m fields) only(keys ...string) bool {
	allowed := make(map[string]bool, len(keys))
	for _, k := range keys {
		allowed[k] = true
	}
	for k := range m {
		if !allowed[k] {
			return false
		}
	}
	return true
}

func (m fields) text(key string) string {
	var v string
	if json.Unmarshal(m[key], &v) != nil {
		return ""
	}
	return v
}

var mosPoolID = regexp.MustCompile(`^[1-9][0-9]{12}$`)

// Require a unique MOS pool, a single slot, an exact filesystem match and
// no occurrence of that ID in other data or parity slots. Reject additional
// device semantics in the selected entry. Keep comments and other arbitrary
// fields out of the evidence used by a later host-change receipt.
func (d *Disk) matchPool(p Pool, raw []byte) {
	d.RegistrationMatches = false
	d.Registration, d.RegisteredPool = "", ""
	if d.Name != p.Disk || !d.validVolume() || d.Filesystem != "ext4" || !canonicalID(d.UUID) || !d.Unique || !jsoncheck.UniqueKeys(raw) {
		return
	}
	var rows []fields
	if json.Unmarshal(raw, &rows) != nil || len(rows) == 0 || len(rows) > 256 {
		return
	}
	ids, names := map[string]bool{}, map[string]bool{}
	occurrences := 0
	var matched string
	for _, row := range rows {
		id, name := row.text("id"), row.text("name")
		key := strings.ToLower(name)
		if id == "" || name == "" || ids[id] || names[key] {
			return
		}
		ids[id], names[key] = true, true
		var data, parity []fields
		if json.Unmarshal(row["data_devices"], &data) != nil || json.Unmarshal(row["parity_devices"], &parity) != nil ||
			data == nil || parity == nil || len(data)+len(parity) > 256 {
			return
		}
		for _, set := range [][]fields{data, parity} {
			for _, slot := range set {
				volume := slot.text("id")
				if volume == "" {
					return
				}
				if strings.EqualFold(volume, d.UUID) {
					occurrences++
				}
			}
		}
		if name != p.Name {
			continue
		}
		if !mosPoolID.MatchString(id) || !row.only("id", "name", "type", "index", "comment", "automount", "data_devices", "parity_devices", "config") ||
			row.text("type") != "single" || len(data) != 1 || len(parity) != 0 {
			return
		}
		entry := data[0]
		if !entry.only("id", "slot", "filesystem", "spindown", "group", "durability") ||
			string(entry["slot"]) != "1" || entry.text("id") != d.UUID || entry.text("filesystem") != "ext4" {
			return
		}
		for _, key := range []string{"group", "durability"} {
			if v, ok := entry[key]; ok && string(v) != "null" {
				return
			}
		}
		var config fields
		auto := string(row["automount"])
		if auto != "true" && auto != "false" || json.Unmarshal(row["config"], &config) != nil ||
			!config.only("encrypted", "shared", "usage_alert", "create_keyfile") || string(config["encrypted"]) != "false" || string(config["shared"]) != "false" {
			return
		}
		// The MOS single-disk form explicitly disables key-file creation
		// for a plain pool. Only an absent option or literal false qualifies.
		if create, present := config["create_keyfile"]; present && string(create) != "false" {
			return
		}
		v, _ := json.Marshal([4]string{id, name, d.UUID, auto})
		sum := sha256.Sum256(v)
		matched = hex.EncodeToString(sum[:])
	}
	if occurrences == 1 && matched != "" {
		d.RegistrationMatches = true
		d.Registration, d.RegisteredPool = matched, p.Name
	}
}
