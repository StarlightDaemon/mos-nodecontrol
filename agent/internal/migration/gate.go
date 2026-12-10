package migration

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

// The LXC start check (pre-start hook) of a gated container is a small shell
// script in <state>/authority/<workload>.hook. LXC runs it before every start
// of that container, whoever asks for the start (MOS's page, boot autostart,
// a SnapRAID restore, a terminal). It runs the decision program, which allows
// the start only while this server holds the workload's authority.
//
// The script tries the installed program first and then a copy the agent
// keeps beside the hooks, so the decision is still made after the plugin is
// uninstalled: a container this server owns keeps starting, and a fenced one
// stays stopped. With neither program present it refuses with a reason
// instead of a bare "not found" (HARDENING H2, D-077). When the container's
// name is known, the script itself first refuses a container whose LXC name
// (LXC_NAME) is another: a copy or a restored backup under a new name
// (HARDENING H3). The decision program is called with the workload ID alone,
// the call every version since 0.9.0 understands, so going back to an older
// version keeps owned containers starting and the name check in force.

// InstalledProgram is where the package installs the decision program.
const InstalledProgram = "/usr/bin/nodecontrold"

// KeptProgram is the file name of the copy in the authority folder.
const KeptProgram = "nodecontrold"

// GateRefusal is what the script prints when no decision program is present.
const GateRefusal = "MOS NodeControl: start refused: the start check program is missing, so this server cannot tell whether it may run this container. See Uninstalling in the MOS NodeControl documentation."

var containerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

// ValidContainerName reports whether name can be written into a start check.
func ValidContainerName(name string) bool { return containerName.MatchString(name) }

// GateScript returns the start check for one workload. name may be empty for
// a workload whose container name is not known here; the runtime helper
// writes the same bytes (runtime.py gate_script).
func GateScript(stateDir, id, name string) []byte {
	kept := filepath.Join(stateDir, "authority", KeptProgram)
	check := ""
	if name != "" {
		check = "if [ \"$LXC_NAME\" != '" + name + "' ]; then\n" +
			"\tprintf '" + nameRefusal(name) + "\\n' \"$LXC_NAME\" >&2\n" +
			"\texit 1\n" +
			"fi\n"
	}
	return []byte("#!/bin/sh\n" +
		"# MOS NodeControl start check: this container may start only while this server holds its authority.\n" +
		check +
		"for p in " + InstalledProgram + " '" + kept + "'; do\n" +
		"\tif [ -x \"$p\" ]; then exec \"$p\" may-start " + id + "; fi\n" +
		"done\n" +
		"echo '" + GateRefusal + "' >&2\n" +
		"exit 1\n")
}

// nameRefusal is the printf format the script prints for a container with
// another name; %s is the name LXC gave. name never holds % or a quote.
func nameRefusal(name string) string {
	return "MOS NodeControl: start refused: container \"%s\" carries the MOS NodeControl start check of container \"" + name +
		"\", so it is a copy, a backup restored under another name, or a renamed container. If " + name +
		" runs on another server, starting this copy would run it twice. See \"A copy of a managed container does not start\" in the MOS NodeControl troubleshooting guide."
}

// legacyGateScript is the start check written by 0.9.20 and earlier.
func legacyGateScript(id string) []byte {
	return []byte("#!/bin/sh\nexec " + InstalledProgram + " may-start " + id + "\n")
}

// twoArgumentGateScript is the start check unreleased development builds
// after 0.9.20 wrote: the name went to the decision program as a second
// argument, which 0.9.20 refuses. It is rewritten in the current form.
func twoArgumentGateScript(stateDir, id, name string) []byte {
	kept := filepath.Join(stateDir, "authority", KeptProgram)
	return []byte("#!/bin/sh\n" +
		"# MOS NodeControl start check: this container may start only while this server holds its authority.\n" +
		"for p in " + InstalledProgram + " '" + kept + "'; do\n" +
		"\tif [ -x \"$p\" ]; then exec \"$p\" may-start " + id + " " + name + "; fi\n" +
		"done\n" +
		"echo '" + GateRefusal + "' >&2\n" +
		"exit 1\n")
}

var (
	gateName       = regexp.MustCompile(`(?m)^if \[ "\$LXC_NAME" != '([a-zA-Z0-9][a-zA-Z0-9_.-]{0,127})' \]; then$`)
	twoArgGateName = regexp.MustCompile(`may-start ([0-9a-f-]{36}) ([a-zA-Z0-9][a-zA-Z0-9_.-]{0,127});`)
)

// gateForm tells which form a start check of workload id is in, and the
// container name it is bound to: "current", "old" (0.9.20 and earlier, or
// the two-argument form of development builds) or "unknown".
func gateForm(stateDir, id string, have []byte) (form, name string) {
	switch {
	case bytes.Equal(have, legacyGateScript(id)):
		return "old", ""
	case bytes.Equal(have, GateScript(stateDir, id, "")):
		return "current", ""
	}
	if m := gateName.FindSubmatch(have); m != nil && bytes.Equal(have, GateScript(stateDir, id, string(m[1]))) {
		return "current", string(m[1])
	}
	if m := twoArgGateName.FindSubmatch(have); m != nil && string(m[1]) == id && bytes.Equal(have, twoArgumentGateScript(stateDir, id, string(m[2]))) {
		return "old", string(m[2])
	}
	return "unknown", ""
}

// authorityFolder opens <state>/authority if it exists and is private to
// this user. It returns nil, nil when there is no such folder.
func authorityFolder(stateDir string) (*os.File, error) {
	path := filepath.Join(stateDir, "authority")
	d, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st, err := d.Stat()
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		d.Close()
		return nil, errors.New("the authority folder is not private")
	}
	return d, nil
}

func readPrivate(path string, limit int64) ([]byte, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || st.Size() > limit {
		return nil, st, errors.New("unexpected file")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	return b, st, err
}

func replacePrivate(dir, name string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(dir, ".gate-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, name))
	}
	if err == nil {
		if d, e := os.Open(dir); e == nil {
			err = d.Sync()
			d.Close()
		}
	}
	return err
}

const maxProgram = 256 << 20

// KeepGateProgram copies the decision program at self into the authority
// folder when that folder exists and the copy differs. Nothing is written on
// a server that has never gated a container.
func KeepGateProgram(stateDir, self string) (bool, error) {
	d, err := authorityFolder(stateDir)
	if err != nil || d == nil {
		return false, err
	}
	d.Close()
	want, _, err := readPrivate(self, maxProgram)
	if err != nil {
		return false, errors.New("the decision program cannot be read")
	}
	dir := filepath.Join(stateDir, "authority")
	have, st, err := readPrivate(filepath.Join(dir, KeptProgram), maxProgram)
	if err == nil && st.Mode().Perm() == 0o700 && sha256.Sum256(have) == sha256.Sum256(want) {
		return false, nil
	}
	if err := replacePrivate(dir, KeptProgram, want, 0o700); err != nil {
		return false, errors.New("the copy of the decision program cannot be saved")
	}
	return true, nil
}

// RefreshGates rewrites start checks written by older versions in the
// current form, with the container name from names (workload ID to LXC
// container name) when known. A start check whose content is not one this
// program wrote is left alone and counted in unknown.
func RefreshGates(stateDir string, names map[string]string) (rewritten, unknown int, err error) {
	d, err := authorityFolder(stateDir)
	if err != nil || d == nil {
		return 0, 0, err
	}
	entries, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return 0, 0, err
	}
	dir := filepath.Join(stateDir, "authority")
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".hook")
		if !ok || !validID(id) {
			continue
		}
		name := names[id]
		if !ValidContainerName(name) {
			name = ""
		}
		have, _, err := readPrivate(filepath.Join(dir, e.Name()), 4096)
		if err != nil {
			unknown++
			continue
		}
		form, bound := gateForm(stateDir, id, have)
		if bound != "" {
			// A check already bound to a name keeps that name.
			name = bound
		}
		want := GateScript(stateDir, id, name)
		switch {
		case form == "unknown":
			unknown++
		case bytes.Equal(have, want):
		default:
			if err := replacePrivate(dir, e.Name(), want, 0o700); err != nil {
				return rewritten, unknown, err
			}
			rewritten++
		}
	}
	return rewritten, unknown, nil
}

// Gate is one start check found in the authority folder.
type Gate struct {
	ID   string `json:"workload"`
	Name string `json:"container,omitempty"`
	// Form is "current", "old" (written by 0.9.20 or earlier, or the
	// two-argument form of development builds) or "unknown".
	Form string `json:"form"`
}

// Gates lists the start checks in the authority folder, sorted by workload.
func Gates(stateDir string) ([]Gate, error) {
	d, err := authorityFolder(stateDir)
	if err != nil || d == nil {
		return nil, err
	}
	entries, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return nil, err
	}
	var out []Gate
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".hook")
		if !ok || !validID(id) {
			continue
		}
		g := Gate{ID: id, Form: "unknown"}
		if have, _, err := readPrivate(filepath.Join(stateDir, "authority", e.Name()), 4096); err == nil {
			g.Form, g.Name = gateForm(stateDir, id, have)
		}
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
