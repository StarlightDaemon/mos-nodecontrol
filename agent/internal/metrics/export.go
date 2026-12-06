package metrics

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ExportInfo is what the agent adds to the export besides the sampler's own
// readings.
type ExportInfo struct {
	PluginVersion string
	MOSVersion    string
}

// Export returns this server's latest readings in the Prometheus text
// exposition format, for a file that node_exporter's textfile collector or a
// similar tool reads (D-031). It holds the same reviewed fields the cluster
// dashboard shows: no addresses, interface names or paths. It returns nil
// until the first sample exists.
func (s *Sampler) Export(info ExportInfo) []byte {
	c := s.Current()
	if c == nil {
		return nil
	}
	st := s.Static()
	var b bytes.Buffer
	family := func(name, help string) {
		fmt.Fprintf(&b, "# HELP mos_nodecontrol_%s %s\n# TYPE mos_nodecontrol_%s gauge\n", name, help, name)
	}
	value := func(name, labels string, v float64) {
		b.WriteString("mos_nodecontrol_" + name + labels + " " + strconv.FormatFloat(v, 'g', -1, 64) + "\n")
	}
	one := func(name, help string, v float64) {
		family(name, help)
		value(name, "", v)
	}
	family("info", "Version of MOS NodeControl and of MOS on this server; the value is always 1.")
	value("info", `{plugin_version="`+label(info.PluginVersion)+`",mos_version="`+label(info.MOSVersion)+`"}`, 1)
	one("sample_time_seconds", "When these readings were taken, as Unix time.", float64(c.Time))
	one("uptime_seconds", "Time since this server started.", float64(c.Uptime))
	one("cpu_threads", "Number of logical processors.", float64(st.Threads))
	one("cpu_busy_percent", "CPU in use over the last 10 seconds, all cores, in percent.", float64(c.CPU))
	one("cpu_steal_percent", "Part of the CPU the host took from this virtual machine, in percent.", float64(c.CPUSteal))
	if len(c.PerCore) > 0 {
		family("cpu_core_busy_percent", "CPU in use over the last 10 seconds per logical processor, in percent.")
		for i, v := range c.PerCore {
			value("cpu_core_busy_percent", `{core="`+strconv.Itoa(i)+`"}`, float64(v))
		}
	}
	one("load1", "Load average over 1 minute.", float64(c.Load[0]))
	one("load5", "Load average over 5 minutes.", float64(c.Load[1]))
	one("load15", "Load average over 15 minutes.", float64(c.Load[2]))
	one("memory_total_bytes", "Installed memory.", float64(c.MemoryTotal))
	one("memory_used_bytes", "Memory in use, without cache.", float64(c.MemoryUsed))
	one("memory_cached_bytes", "Memory used as cache.", float64(c.MemoryCache))
	one("memory_available_bytes", "Memory available to programs.", float64(c.MemoryAvail))
	one("swap_total_bytes", "Swap space.", float64(c.SwapTotal))
	one("swap_used_bytes", "Swap space in use.", float64(c.SwapUsed))
	family("network_receive_bytes_per_second", "Network data received per second: on the cluster interface (primary) and on all physical interfaces (all).")
	value("network_receive_bytes_per_second", `{scope="primary"}`, float64(c.RxPrimary))
	value("network_receive_bytes_per_second", `{scope="all"}`, float64(c.RxAll))
	family("network_transmit_bytes_per_second", "Network data sent per second: on the cluster interface (primary) and on all physical interfaces (all).")
	value("network_transmit_bytes_per_second", `{scope="primary"}`, float64(c.TxPrimary))
	value("network_transmit_bytes_per_second", `{scope="all"}`, float64(c.TxAll))
	if c.Temp != nil {
		one("cpu_temperature_celsius", "CPU temperature.", float64(*c.Temp))
	}
	if len(c.Pools) > 0 {
		family("pool_size_bytes", "Size of a pool.")
		for _, p := range c.Pools {
			value("pool_size_bytes", `{pool="`+label(p.Name)+`"}`, float64(p.Total))
		}
		family("pool_available_bytes", "Free space of a pool.")
		for _, p := range c.Pools {
			value("pool_available_bytes", `{pool="`+label(p.Name)+`"}`, float64(p.Available))
		}
		// Only where a filesystem keeps space back for root, so a file from a
		// server without such a filesystem reads as it did before.
		reserved := false
		for _, p := range c.Pools {
			reserved = reserved || p.Reserved > 0
		}
		if reserved {
			family("pool_reserved_bytes", "Free space of a pool that only root may use. In use = size - available - reserved.")
			for _, p := range c.Pools {
				value("pool_reserved_bytes", `{pool="`+label(p.Name)+`"}`, float64(p.Reserved))
			}
		}
	}
	return b.Bytes()
}

// label escapes a label value as the text format asks: backslash, double
// quote and line feed.
func label(v string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
}

// ExportTarget says where the export file goes. PoolRoot is the mount point
// of the pool that Path is on.
type ExportTarget struct {
	PoolRoot string
	Path     string
	// AnyDevice skips the check that PoolRoot is a mounted filesystem of its
	// own. Tests set it: their pools are plain folders.
	AnyDevice bool
}

// WriteExport writes data to the target through a temporary file in the
// same folder, readable by everyone (the reading tool is usually not root).
//
// The agent runs as root and the path is the administrator's choice, so the
// write must not be led anywhere else. It starts from the pool's mount
// point, which must be a filesystem of its own, and walks down one folder at
// a time without following links and without leaving that filesystem; every
// step and the write itself use the folder that was opened and checked, not
// the path again. The last folder must already exist, belong to the agent's
// own user and be writable by nobody else, or another user of the server
// could swap what is in it.
func WriteExport(target ExportTarget, data []byte) error {
	rel, err := filepath.Rel(target.PoolRoot, target.Path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return errors.New("the metrics file is not on the pool")
	}
	parts := strings.Split(rel, string(filepath.Separator))
	name := parts[len(parts)-1]

	const dirFlags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fd, err := syscall.Open(target.PoolRoot, dirFlags, 0)
	if err != nil {
		return fmt.Errorf("the pool for the metrics file cannot be opened: %s", target.PoolRoot)
	}
	defer func() { _ = syscall.Close(fd) }()
	var root, st syscall.Stat_t
	if err := syscall.Fstat(fd, &root); err != nil {
		return err
	}
	if !target.AnyDevice {
		up, err := syscall.Openat(fd, "..", dirFlags, 0)
		if err != nil {
			return err
		}
		err = syscall.Fstat(up, &st)
		_ = syscall.Close(up)
		if err != nil {
			return err
		}
		if st.Dev == root.Dev {
			return fmt.Errorf("the pool for the metrics file is not mounted: %s", target.PoolRoot)
		}
	}
	st = root
	for _, part := range parts[:len(parts)-1] {
		next, err := syscall.Openat(fd, part, dirFlags, 0)
		if err != nil {
			return fmt.Errorf("the folder for the metrics file does not exist or is a link: %s", filepath.Dir(target.Path))
		}
		_ = syscall.Close(fd)
		fd = next
		if err := syscall.Fstat(fd, &st); err != nil {
			return err
		}
		if st.Dev != root.Dev {
			return fmt.Errorf("the folder for the metrics file is on another filesystem than the pool: %s", filepath.Dir(target.Path))
		}
	}
	if int(st.Uid) != os.Geteuid() || st.Mode&0o022 != 0 {
		return fmt.Errorf("the folder for the metrics file must belong to root and be writable only by root: %s", filepath.Dir(target.Path))
	}

	temp := fmt.Sprintf(".%s.%d.tmp", name, os.Getpid())
	_ = syscall.Unlinkat(fd, temp) // left by a run that was killed mid-write
	out, err := syscall.Openat(fd, temp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(out), temp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		// Renaming replaces a link of that name itself; it never writes
		// through it.
		err = syscall.Renameat(fd, temp, fd, name)
	}
	if err != nil {
		_ = syscall.Unlinkat(fd, temp)
		return err
	}
	return nil
}
