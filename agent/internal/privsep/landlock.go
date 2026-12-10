package privsep

import (
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"syscall"
	"unsafe"
)

// Filesystem confinement of the network process with Landlock (OL-063,
// D-053). Landlock is a Linux security module that any process may use on
// itself, without privileges, once no_new_privs is set. The network process
// restricts itself on the thread that starts it again (LockDown), so the
// restarted program, every thread it makes and anything it could ever start
// are confined. It may then read only what it needs (its own folder in RAM,
// /proc, /sys, /etc, /usr and two device files) and write only in its own
// folder. Pools, the boot device, /var (with LXC's and Docker's folders) and
// /run outside its folder are out of reach, for reading and for writing.
// Connecting to a Unix socket by name, an abstract socket or a loopback port
// is not restricted by these rules; ordinary permissions decide those.
// Where the kernel has no Landlock, the process runs as before and says so.

// Landlock system calls: the same numbers on every architecture (Linux 5.13).
const (
	sysLandlockCreateRuleset = 444
	sysLandlockAddRule       = 445
	sysLandlockRestrictSelf  = 446

	landlockCreateRulesetVersion = 1
	landlockRulePathBeneath      = 1

	// O_PATH, the same value on amd64 and arm64; the syscall package lacks it.
	oPath = 0x200000
)

// Access rights, by Landlock ABI version.
const (
	llExecute    = 1 << 0
	llWriteFile  = 1 << 1
	llReadFile   = 1 << 2
	llReadDir    = 1 << 3
	llRemoveDir  = 1 << 4
	llRemoveFile = 1 << 5
	llMakeChar   = 1 << 6
	llMakeDir    = 1 << 7
	llMakeReg    = 1 << 8
	llMakeSock   = 1 << 9
	llMakeFifo   = 1 << 10
	llMakeBlock  = 1 << 11
	llMakeSym    = 1 << 12
	llRefer      = 1 << 13 // ABI 2
	llTruncate   = 1 << 14 // ABI 3
	llIoctlDev   = 1 << 15 // ABI 5

	llFileRights = llExecute | llWriteFile | llReadFile | llTruncate | llIoctlDev
)

type landlockRulesetAttr struct {
	handledAccessFS uint64
}

type landlockPathBeneathAttr struct {
	allowedAccess uint64
	parentFD      int32
}

// Confinement is what the network process reports about itself, in fixed
// words: "landlock ABI <n>" or "none: <reason>".
const ConfinementPrefix = "filesystem confinement: "

func landlockABI() int {
	v, _, errno := syscall.Syscall(sysLandlockCreateRuleset, 0, 0, landlockCreateRulesetVersion)
	if errno != 0 {
		return 0
	}
	return int(v)
}

func handledFor(abi int) uint64 {
	h := uint64(llExecute | llWriteFile | llReadFile | llReadDir | llRemoveDir | llRemoveFile | llMakeChar |
		llMakeDir | llMakeReg | llMakeSock | llMakeFifo | llMakeBlock | llMakeSym)
	if abi >= 2 {
		h |= llRefer
	}
	if abi >= 3 {
		h |= llTruncate
	}
	if abi >= 5 {
		h |= llIoctlDev
	}
	return h
}

// readOnlyPaths may be read by the network process; nothing else outside its
// own folder can be.
var readOnlyPaths = []string{"/proc", "/sys", "/etc", "/usr"}

// readOnlyFiles are single files it may read (and, for /dev/null, write).
var readOnlyFiles = []string{"/dev/null", "/dev/urandom"}

// confine restricts the calling thread (and so, after exec, the program it
// becomes) to its own folder dir, the read-only paths and its binary. It
// returns the ABI used, or 0 and why not.
func confine(dir, binary string) (int, error) {
	abi := landlockABI()
	if abi <= 0 {
		return 0, errors.New("kernel has no Landlock")
	}
	handled := handledFor(abi)
	attr := landlockRulesetAttr{handledAccessFS: handled}
	fd, _, errno := syscall.Syscall(sysLandlockCreateRuleset, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if errno != 0 {
		return 0, fmt.Errorf("Landlock refused the rule set: %v", errno)
	}
	ruleset := int(fd)
	defer syscall.Close(ruleset)
	allow := func(path string, access uint64, required bool) error {
		f, err := syscall.Open(path, oPath|syscall.O_CLOEXEC, 0)
		if err != nil {
			if required {
				return err
			}
			return nil
		}
		defer syscall.Close(f)
		var st syscall.Stat_t
		if err := syscall.Fstat(f, &st); err != nil {
			return err
		}
		if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			access &= llFileRights
		}
		rule := landlockPathBeneathAttr{allowedAccess: access & handled, parentFD: int32(f)}
		if _, _, errno := syscall.Syscall6(sysLandlockAddRule, uintptr(ruleset), landlockRulePathBeneath, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
			return fmt.Errorf("Landlock refused a rule for %s: %v", path, errno)
		}
		return nil
	}
	if err := allow(dir, handled&^(llMakeChar|llMakeBlock|llExecute), true); err != nil {
		return 0, err
	}
	for _, p := range readOnlyPaths {
		if err := allow(p, llReadFile|llReadDir, false); err != nil {
			return 0, err
		}
	}
	for _, p := range readOnlyFiles {
		if err := allow(p, llReadFile|llWriteFile, false); err != nil {
			return 0, err
		}
	}
	if err := allow(binary, llExecute|llReadFile, true); err != nil {
		return 0, err
	}
	// A dynamically linked binary (the test binaries) also needs its
	// loader; the installed binary is static and has none.
	if interp := interpreter(binary); interp != "" {
		if err := allow(interp, llExecute|llReadFile, false); err != nil {
			return 0, err
		}
	}
	if _, _, errno := syscall.Syscall(sysLandlockRestrictSelf, uintptr(ruleset), 0, 0); errno != 0 {
		return 0, fmt.Errorf("Landlock refused to restrict: %v", errno)
	}
	return abi, nil
}

// interpreter is the ELF loader binary names, or "".
func interpreter(binary string) string {
	f, err := elf.Open(binary)
	if err != nil {
		return ""
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP && p.Filesz > 1 && p.Filesz < 4096 {
			b, err := io.ReadAll(p.Open())
			if err == nil && len(b) > 1 && b[0] == '/' {
				return string(b[:len(b)-1]) // ends with a NUL
			}
		}
	}
	return ""
}

// selfBinary is the program's own file, which it starts again. It is
// opened through /proc/self/exe, so it is still found after an update
// replaced the file on disk before a restart of the network process; the
// path the link names then no longer exists.
func selfBinary() string { return selfExe }

// Confinement says, in fixed words, whether this process is confined: it
// asks the kernel for its Landlock version and then tries to open "/", which
// a confined network process may not read. The environment is left as it is
// (the network process has exactly two variables).
func Confinement() string {
	abi := landlockABI()
	if abi <= 0 {
		return ConfinementPrefix + "none: kernel has no Landlock"
	}
	fd, err := syscall.Open("/", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err == nil {
		syscall.Close(fd)
		return ConfinementPrefix + "none: Landlock could not be applied"
	}
	return fmt.Sprintf("%slandlock ABI %d", ConfinementPrefix, abi)
}

// ValidConfinement accepts only the lines Confinement writes, and returns
// the words after the prefix.
func ValidConfinement(line string) (string, bool) {
	rest, ok := cutPrefix(line, ConfinementPrefix)
	if !ok {
		return "", false
	}
	switch {
	case rest == "none: kernel has no Landlock", rest == "none: Landlock could not be applied":
		return rest, true
	case len(rest) == len("landlock ABI 1") && rest[:len("landlock ABI ")] == "landlock ABI " && rest[len(rest)-1] >= '1' && rest[len(rest)-1] <= '9':
		return rest, true
	}
	return "", false
}

func cutPrefix(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || s[:len(prefix)] != prefix {
		return "", false
	}
	return s[len(prefix):], true
}
