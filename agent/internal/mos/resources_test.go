package mos

import (
	"strings"
	"testing"
)

func TestMemoryCounters(t *testing.T) {
	total, avail := memoryBytes(strings.NewReader("Other: 1 kB\nMemTotal: 42 kB\nMemAvailable: 0 kB\n"))
	if total == nil || *total != 42*1024 || avail == nil || *avail != 0 {
		t.Fatal("expected a total and an explicit zero for availability")
	}
	total, avail = memoryBytes(strings.NewReader("MemTotal: 18446744073709551615 kB\nMemAvailable: 21 MB\n"))
	if total != nil || avail != nil {
		t.Fatal("invalid counters should be absent")
	}
}
