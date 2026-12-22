package vmguard

import (
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Accept only direct invocation by the installed root hypervisor. Do not
// use PATH, argv[0], process names or environment variables as identity.
func callingHypervisor() (launchProcess, error) {
	pid := os.Getppid()
	p, err := inspectDaemon(pid)
	if err != nil || pid != os.Getppid() {
		return launchProcess{}, ErrLaunch
	}
	return p, nil
}

func inspectDaemon(pid int) (launchProcess, error) {
	if os.Geteuid() != 0 || pid <= 1 {
		return launchProcess{}, ErrLaunch
	}
	proc := "/proc/" + strconv.Itoa(pid)
	path, err := os.Readlink(proc + "/exe")
	if err != nil {
		return launchProcess{}, ErrLaunch
	}
	boot, err := smallProcessFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return launchProcess{}, ErrLaunch
	}
	stat, err := smallProcessFile(proc + "/stat")
	if err != nil {
		return launchProcess{}, ErrLaunch
	}
	p := launchProcess{Boot: strings.TrimSpace(boot), PID: pid, Since: processTicks(stat, pid), Daemon: path}
	if !p.valid() {
		return launchProcess{}, ErrLaunch
	}
	actual, err := os.Stat(proc + "/exe")
	if err != nil {
		return launchProcess{}, ErrLaunch
	}
	known, err := os.Lstat(path)
	if err != nil || !known.Mode().IsRegular() || known.Mode().Perm()&0022 != 0 || known.Mode().Perm()&0100 == 0 ||
		known.Sys().(*syscall.Stat_t).Uid != 0 || !os.SameFile(known, actual) {
		return launchProcess{}, ErrLaunch
	}
	status, err := smallProcessFile(proc + "/status")
	if err != nil || !rootIDs(status) {
		return launchProcess{}, ErrLaunch
	}
	return p, nil
}

func smallProcessFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", ErrLaunch
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 16385))
	if err != nil || len(raw) > 16384 {
		return "", ErrLaunch
	}
	return string(raw), nil
}

// Linux /proc/PID/stat includes the command in parentheses. Embedded
// spaces and parentheses must not move field 22 (start time).
func processTicks(stat string, pid int) uint64 {
	i := strings.LastIndexByte(stat, ')')
	if !strings.HasPrefix(stat, strconv.Itoa(pid)+" (") || i < 0 {
		return 0
	}
	fields := strings.Fields(stat[i+1:])
	if len(fields) < 20 || len(fields[0]) != 1 || strings.ContainsAny(fields[0], "ZxX") {
		return 0
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0
	}
	return ticks
}

func rootIDs(status string) bool {
	found := false
	for _, line := range strings.Split(status, "\n") {
		if strings.HasPrefix(line, "Uid:") {
			if found || strings.Join(strings.Fields(line), " ") != "Uid: 0 0 0 0" {
				return false
			}
			found = true
		}
	}
	return found
}
