package control

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"syscall"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/jsoncheck"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/privatefile"
)

var (
	errPlacementTags  = errors.New("could not verify this server's placement tags. Check private storage and the saved tags before continuing")
	errPlacementRules = errors.New("could not verify this server's placement rules. Check private storage and restore the original rules before planning a move")
)

func (t tagsFile) validPlacement() bool {
	return t.Version == 1 && cleanReceived(t.Tags) != nil
}

func (f rulesFile) validPlacement() bool {
	if f.Version != 1 || f.Rules == nil || len(f.Rules) > maxRules {
		return false
	}
	for ref, r := range f.Rules {
		if !workloadRef(ref) || cleanReceived(r.Needs) == nil || cleanReceived(r.Avoid) == nil || len(r.Needs)+len(r.Avoid) == 0 {
			return false
		}
		for _, tag := range r.Needs {
			if slices.Contains(r.Avoid, tag) {
				return false
			}
		}
	}
	return true
}

func samePlacementFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.Sys().(*syscall.Stat_t).Ctim == b.Sys().(*syscall.Stat_t).Ctim
}

func placementCurrent(dir *os.File, name string, original os.FileInfo) bool {
	current, err := privatefile.PinState(dir.Name())
	if err != nil {
		return false
	}
	defer current.Close()
	a, e1 := dir.Stat()
	b, e2 := current.Stat()
	if e1 != nil || e2 != nil || !os.SameFile(a, b) {
		return false
	}
	st, err := privatefile.Inspect(current, name, false)
	return err == nil && samePlacementFile(original, st)
}

// Only a missing entry in an accessible, private directory means first
// use. A damaged record must block a read and every attempted update.
func placementRecord(path string, value interface{ validPlacement() bool }, edit func() error) error {
	var name string
	var limit int64
	var unavailable error
	switch value.(type) {
	case *tagsFile:
		name, limit, unavailable = TagsFile, 8<<10, errPlacementTags
	case *rulesFile:
		name, limit, unavailable = RulesFile, 256<<10, errPlacementRules
	default:
		return errPlacementRules
	}
	dir, err := privatefile.PinState(path)
	if err != nil {
		return unavailable
	}
	defer dir.Close()
	if edit != nil && unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return unavailable
	}
	original, err := privatefile.Inspect(dir, name, false)
	if err != nil {
		return unavailable
	}
	if original != nil {
		if original.Size() <= 0 || original.Size() > limit {
			return unavailable
		}
		f, err := privatefile.OpenTransfer(dir, name, false)
		if err != nil {
			return unavailable
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		st, e := privatefile.CheckTransfer(dir, name, f)
		if err != nil || e != nil || !samePlacementFile(original, st) || int64(len(data)) != original.Size() ||
			!jsoncheck.UniqueKeys(data) || decode(bytes.NewReader(data), value) != nil || !value.validPlacement() {
			return unavailable
		}
	}
	if !placementCurrent(dir, name, original) {
		return unavailable
	}
	if edit == nil {
		return nil
	}
	if err := edit(); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil || !value.validPlacement() || int64(len(data)) > limit || !jsoncheck.UniqueKeys(data) ||
		!replacePlacement(dir, name, original, data) {
		return unavailable
	}
	return nil
}

func replacePlacement(dir *os.File, name string, original os.FileInfo, data []byte) bool {
	fd := int(dir.Fd())
	tmp := "." + name + "-" + uuid.NewString()
	f, err := privatefile.Append(dir, tmp, nil)
	if err != nil {
		return false
	}
	defer f.Close()
	// Keep the open descriptor until the new name has been verified.
	defer func() {
		if _, err := privatefile.CheckTransfer(dir, tmp, f); err == nil {
			_ = unix.Unlinkat(fd, tmp, 0)
		}
	}()
	if n, err := f.Write(data); err != nil || n != len(data) || f.Sync() != nil {
		return false
	}
	if _, err := privatefile.CheckTransfer(dir, tmp, f); err != nil || !placementCurrent(dir, name, original) {
		return false
	}
	var flags uint
	if original == nil {
		flags = unix.RENAME_NOREPLACE
	}
	if unix.Renameat2(fd, tmp, fd, name, flags) != nil || dir.Sync() != nil {
		return false
	}
	written, err := privatefile.CheckTransfer(dir, name, f)
	return err == nil && placementCurrent(dir, name, written)
}
