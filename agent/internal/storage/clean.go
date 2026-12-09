package storage

import "time"

// Clean bounds and checks an answer received from another server before it
// is shown: names must look like names, numbers must be possible, and the
// closed words must be ones this version knows.
func Clean(a Answer) Answer {
	out := Answer{ObservedAt: a.ObservedAt, SMART: "none", Disks: []Disk{}, Pools: []Pool{}, History: "none"}
	if out.ObservedAt < 0 || out.ObservedAt > time.Now().Add(24*time.Hour).Unix() {
		out.ObservedAt = 0
	}
	if a.SMART == "smartd" {
		out.SMART = "smartd"
	}
	if a.History == "pool" {
		out.History = "pool"
	}
	for _, d := range a.Disks {
		if len(out.Disks) >= MaxDisks {
			break
		}
		if d.Name != "" && !kernel.MatchString(d.Name) {
			d.Name = ""
		}
		d.Model = printable(d.Model, 64)
		switch d.Type {
		case "ata", "nvme", "scsi":
		default:
			d.Type = ""
		}
		if d.TempC != nil && (*d.TempC <= 0 || *d.TempC >= 150) {
			d.TempC = nil
		}
		if d.Updated < 0 {
			d.Updated = 0
		}
		d.Attention = false
		for _, c := range []*uint64{d.Reallocated, d.Pending, d.Uncorrectable, d.Reported} {
			if c != nil && *c > 0 {
				d.Attention = true
			}
		}
		out.Disks = append(out.Disks, d)
	}
	seen := map[string]bool{}
	for _, p := range a.Pools {
		if len(out.Pools) >= MaxPools {
			break
		}
		if !poolName.MatchString(p.Name) || seen[p.Name] {
			continue
		}
		seen[p.Name] = true
		row := Pool{Name: p.Name, Forecast: cleanForecast(p.Forecast)}
		if p.Parity != nil {
			row.Parity = &Parity{Running: p.Parity.Running, Sync: cleanRun(p.Parity.Sync), Scrub: cleanRun(p.Parity.Scrub), GoodSync: max(p.Parity.GoodSync, 0)}
			if c := p.Parity.Check; c != nil {
				row.Parity.Check = &Check{Time: printable(c.Time, 32), Status: printable(c.Status, 120), Errors: nonNegative(c.Errors), Unrecoverable: nonNegative(c.Unrecoverable)}
			}
		}
		out.Pools = append(out.Pools, row)
	}
	return out
}

func cleanForecast(f Forecast) Forecast {
	out := Forecast{State: "unknown"}
	switch f.State {
	case "rising":
		if f.Days == nil || *f.Days < 0 || *f.Days > Horizon {
			return out
		}
		d := *f.Days
		out.Days = &d
	case "steady", "learning":
	default:
		return out
	}
	out.State = f.State
	if f.Points > 0 && f.Points <= MaxPoints {
		out.Points = f.Points
	}
	if f.Since > 0 {
		out.Since = f.Since
	}
	return out
}

func nonNegative(n *int) *int {
	if n == nil || *n < 0 {
		return nil
	}
	v := *n
	return &v
}
