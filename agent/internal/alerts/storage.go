package alerts

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Storage notices (docs/FUTURE-FEATURES.md F-06, DECISIONS D-063). MOS
// already sends its own notices about disk health (its smartd) and about
// each SnapRAID run that fails, so this plugin adds only what MOS does not
// watch: parity that has gone stale, and a pool that is filling up.

// ForecastDays: the forecast notice is raised when a pool would be full
// within this many days at its recent rate.
const ForecastDays = 14

// PoolStorage is what the storage notices look at for one pool.
type PoolStorage struct {
	Pool string
	// Parity: the pool has SnapRAID parity. LastSync is the last successful
	// sync seen (Unix seconds), 0 when none is known; Running: an operation
	// is under way.
	Parity   bool
	LastSync int64
	Running  bool
	// Rising: the forecast has a number of days, FullDays.
	Rising   bool
	FullDays int
}

func storageWords(s Settings) string {
	out := ""
	if s.ParityDays != 0 {
		out += ", parity " + strconv.Itoa(s.ParityDays)
	}
	if s.Forecast {
		out += ", forecast on"
	}
	return out
}

func (e *Engine) wantedStorage(key string) bool {
	switch {
	case strings.HasPrefix(key, "parity-"):
		return e.settings.ParityDays != 0
	case strings.HasPrefix(key, "forecast-"):
		return e.settings.Forecast
	}
	return false
}

type checkFunc func(key string, on, known, over bool, window time.Duration, detail, raised, cleared string)

func (e *Engine) storageTick(now time.Time, host string, pools []PoolStorage, check checkFunc) {
	s := e.settings
	seen := map[string]bool{}
	for _, p := range pools {
		parity, filling := "parity-"+p.Pool, "forecast-"+p.Pool
		seen[parity], seen[filling] = true, true
		// No sync known (MOS keeps its logs in RAM, so none after a restart
		// until the first one) is not a reason to raise: it is unknown.
		age := now.Sub(time.Unix(p.LastSync, 0))
		check(parity, s.ParityDays != 0 && p.Parity, p.LastSync > 0 && !p.Running, age >= time.Duration(s.ParityDays)*24*time.Hour, 0, "parity",
			fmt.Sprintf("Pool %s on %s has had no successful parity sync for %d days (limit %d days).", p.Pool, host, int(age.Hours()/24), s.ParityDays),
			fmt.Sprintf("Pool %s on %s has a recent parity sync again.", p.Pool, host))
		check(filling, s.Forecast, true, p.Rising && p.FullDays <= ForecastDays, 0, "pool forecast",
			fmt.Sprintf("Pool %s on %s will be full in about %d days at its rate of the last two weeks.", p.Pool, host, p.FullDays),
			fmt.Sprintf("Pool %s on %s is no longer expected to fill within %d days.", p.Pool, host, ForecastDays))
	}
	// A pool that is gone takes its conditions with it.
	for key := range e.local {
		if (strings.HasPrefix(key, "parity-") || strings.HasPrefix(key, "forecast-")) && !seen[key] {
			delete(e.local, key)
		}
	}
}
