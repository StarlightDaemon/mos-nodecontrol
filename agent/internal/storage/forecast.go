package storage

import (
	"math"
	"time"
)

const (
	// Window is how far back the line is drawn; MinSpan is the least time
	// its points must cover before a forecast is given.
	Window  = 14 * 24 * time.Hour
	MinSpan = 7 * 24 * time.Hour
	// Horizon: a pool that would take longer than this to fill is "steady".
	Horizon = 365
)

// forecast draws a straight line (least squares) through the pool's usage
// over the last Window since its size last changed, and says how many days
// the free space lasts at that rate.
func forecast(q *poolRecord, available uint64, now time.Time) Forecast {
	out := Forecast{State: "learning"}
	if q == nil || len(q.Points) == 0 {
		return out
	}
	pts := q.Points
	size := pts[len(pts)-1][2]
	start := len(pts) - 1
	from := uint64(now.Add(-Window).Unix())
	for start > 0 && pts[start-1][2] == size && pts[start-1][0] >= from {
		start--
	}
	pts = pts[start:]
	out.Points, out.Since = len(pts), int64(pts[0][0])
	if len(pts) < 3 || time.Duration(pts[len(pts)-1][0]-pts[0][0])*time.Second < MinSpan {
		return out
	}
	// Seconds from the first point and bytes, as floats: exact enough for
	// a forecast in days.
	var n, sx, sy, sxx, sxy float64
	t0 := float64(pts[0][0])
	for _, p := range pts {
		x, y := float64(p[0])-t0, float64(p[1])
		n++
		sx += x
		sy += y
		sxx += x * x
		sxy += x * y
	}
	den := n*sxx - sx*sx
	if den <= 0 {
		return out
	}
	slope := (n*sxy - sx*sy) / den // bytes a second
	out.State = "steady"
	if slope <= 0 {
		return out
	}
	days := float64(available) / slope / 86400
	if math.IsNaN(days) || days > Horizon {
		return out
	}
	d := int(days)
	out.State, out.Days = "rising", &d
	return out
}
