package agent

import (
	"github.com/StarlightDaemon/mos-nodecontrol/internal/alerts"
	"github.com/StarlightDaemon/mos-nodecontrol/internal/storage"
)

// storageReading turns the storage report into what the storage notices
// look at (D-063).
func storageReading(a storage.Answer) []alerts.PoolStorage {
	out := make([]alerts.PoolStorage, 0, len(a.Pools))
	for _, p := range a.Pools {
		r := alerts.PoolStorage{Pool: p.Name}
		if p.Parity != nil {
			r.Parity, r.Running = true, p.Parity.Running
			r.LastSync = p.Parity.GoodSync
		}
		if p.Forecast.State == "rising" && p.Forecast.Days != nil {
			r.Rising, r.FullDays = true, *p.Forecast.Days
		}
		out = append(out, r)
	}
	return out
}
