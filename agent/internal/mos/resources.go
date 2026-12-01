// Package mos samples Linux resource counters only when an operator requests status.
package mos

import (
	"bufio"
	"io"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// Resources holds independently available measurements. Linux reports the
// one-minute load average as a count of tasks, not a CPU usage percentage.
type Resources struct {
	LogicalCPUs int      `json:"logical_cpus"`
	Load1       *float64 `json:"load_1m,omitempty"`
	MemoryTotal *uint64  `json:"memory_total_bytes,omitempty"`
	MemoryAvail *uint64  `json:"memory_available_bytes,omitempty"`
}

func ReadResources() Resources {
	r := Resources{LogicalCPUs: runtime.NumCPU()}
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(b))
		if len(fields) > 0 {
			if load, err := strconv.ParseFloat(fields[0], 64); err == nil && load >= 0 && !math.IsInf(load, 0) {
				r.Load1 = &load
			}
		}
	}
	f, err := os.Open("/proc/meminfo")
	if err == nil {
		defer f.Close()
		r.MemoryTotal, r.MemoryAvail = memoryBytes(f)
	}
	return r
}

func memoryBytes(input io.Reader) (total, available *uint64) {
	scanner := bufio.NewScanner(input)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 3 || fields[2] != "kB" {
			continue
		}
		n, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil || n > math.MaxUint64/1024 {
			continue
		}
		size := n * 1024
		switch fields[0] {
		case "MemTotal:":
			total = &size
		case "MemAvailable:":
			available = &size
		}
	}
	if scanner.Err() != nil {
		return nil, nil
	}
	return total, available
}

type PoolSpace struct {
	Total     uint64 `json:"total_bytes"`
	Available uint64 `json:"available_bytes"`
}

// Space returns capacity as reported by the open filesystem. The caller checks
// the mount itself and uses this reading only for display.
func Space(path string) (*PoolSpace, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return nil, err
	}
	size := uint64(stat.Bsize)
	return &PoolSpace{Total: stat.Blocks * size, Available: stat.Bavail * size}, nil
}
