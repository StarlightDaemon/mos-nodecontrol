package agent

import (
	"math"
	"testing"

	"github.com/StarlightDaemon/mos-nodecontrol/internal/health"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/metrics"
)

// The pool-full limit is compared with the figure the page shows: space in
// use out of usable space, without the filesystem's reserve (D-038).
func TestAlertReadingUsesThePagesPoolFigure(t *testing.T) {
	const gib = 1 << 30
	r := alertReading(health.Report{}, &metrics.Current{Pools: []metrics.Pool{
		{Name: "tank", Total: 1000 * gib, Available: 930 * gib, Reserved: 50 * gib}, // 20 of 950: 2.1 %
		{Name: "fast", Total: 1000 * gib, Available: 900 * gib},                     // 10 %
		{Name: "broken", Total: 100, Available: 60, Reserved: 60},                   // senseless: skipped
	}})
	if !r.PoolKnown || r.PoolName != "fast" || math.Abs(r.PoolPercent-10) > 1e-9 {
		t.Fatalf("fullest pool: %+v", r)
	}
	// A pool with a reserve reaches the limit when the space people can use
	// is that full: 90 % of 950 GiB in use, 95 GiB still available.
	r = alertReading(health.Report{}, &metrics.Current{Pools: []metrics.Pool{{Name: "tank", Total: 1000 * gib, Available: 95 * gib, Reserved: 50 * gib}}})
	if !r.PoolKnown || math.Abs(r.PoolPercent-90) > 1e-9 {
		t.Fatalf("%+v", r)
	}
	// Full for everyone but root is 100 %, not 95 %.
	r = alertReading(health.Report{}, &metrics.Current{Pools: []metrics.Pool{{Name: "tank", Total: 1000 * gib, Available: 0, Reserved: 50 * gib}}})
	if !r.PoolKnown || r.PoolPercent != 100 {
		t.Fatalf("%+v", r)
	}
	// No pool read yet: no figure, so nothing is raised and nothing cleared.
	if r = alertReading(health.Report{}, &metrics.Current{PoolsPending: true}); r.PoolKnown {
		t.Fatalf("%+v", r)
	}
}
