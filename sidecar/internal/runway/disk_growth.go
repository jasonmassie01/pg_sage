package runway

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
	"github.com/pg-sage/sidecar/internal/urgency"
)

type diskPoint struct {
	at      time.Time
	db, wal float64
}

type diskState struct {
	issue *Runway
	known bool
}

// Free space counts every WAL byte. Estimating growth discounts normal
// recycling, and a window with a missing directory uses database size only.
func (x diskPoint) growth(cap float64) float64 {
	if !probes.Known(x.wal) || !probes.Known(cap) || cap <= 0 {
		return x.db
	}
	return x.db + max(0, x.wal-cap)
}

func diskReading(xs []diskPoint, c DiskCapacity, cap float64) diskState {
	if len(xs) == 0 || !probes.Known(c.Bytes) || c.Bytes <= 0 {
		return diskState{}
	}
	last := xs[len(xs)-1]
	minimum := !probes.Known(last.wal)
	used := last.db
	if !minimum {
		used += last.wal
	}
	for i := len(xs) - 1; i > 0; i-- {
		if xs[i].growth(cap) < .9*xs[i-1].growth(cap) {
			xs = xs[i:]
			break
		}
	}
	d := urgency.Disk{Free: int64(max(0, c.Bytes-used)),
		PerDay1h: diskRate(xs, cap, time.Hour), PerDay24h: diskRate(xs, cap, 24*time.Hour),
		PerDay7d: diskRate(xs, cap, 7*24*time.Hour)}
	u, by, horizon, why := urgency.Of(urgency.Signal{At: last.at, Fact: d})
	if u == urgency.None {
		return diskState{known: !minimum && !urgency.CantTell(why)}
	}
	r := walRunway(probes.RunwayTrend{Kind: probes.RunwayDiskUsed})
	r.Severity, r.Title = SeverityWarning, why
	if u == urgency.Now {
		r.Severity = SeverityCritical
	}
	r.Recommendation = "Check free space on the host. Add capacity or remove unneeded files safely."
	if minimum {
		r.Recommendation = "At least the database size is in use. " +
			"WAL size could not be measured. " + r.Recommendation
	}
	r.Detail = map[string]any{"urgency": string(u), "why": why, "horizon": horizon,
		"runway_kind": probes.RunwayDiskUsed, "minimum_usage": minimum, "last_value": used,
		"capacity_source": c.Source, "limit": c.Bytes, "free_bytes": d.Free, "samples": len(xs),
		"per_day_1h": finiteOrNil(d.PerDay1h), "per_day_24h": finiteOrNil(d.PerDay24h),
		"per_day_7d": finiteOrNil(d.PerDay7d)}
	if by != nil {
		r.Detail["due_at"] = by.UTC()
		r.SecondsToLimit = by.Sub(last.at).Seconds()
		r.Detail["seconds_to_limit"] = r.SecondsToLimit
	}
	return diskState{issue: &r, known: true}
}

func diskRate(xs []diskPoint, cap float64, window time.Duration) float64 {
	last := xs[len(xs)-1]
	start := last.at.Add(-window)
	for len(xs) > 1 && xs[1].at.Before(start) {
		xs = xs[1:]
	}
	if len(xs) < 2 {
		return math.NaN()
	}
	first := xs[0]
	elapsed := last.at.Sub(first.at)
	if elapsed <= 0 || elapsed > window*2 {
		return math.NaN()
	}
	for _, v := range xs {
		if !probes.Known(v.wal) {
			cap = math.NaN()
			break
		}
	}
	switch window {
	case time.Hour:
		if len(xs) < 4 {
			return math.NaN()
		}
		for i := len(xs) - 1; i >= len(xs)-3; i-- {
			if xs[i].growth(cap) <= xs[i-1].growth(cap) || xs[i-1].at.Before(start) {
				return math.NaN()
			}
		}
	case 24 * time.Hour:
		if elapsed < 6*time.Hour {
			return math.NaN()
		}
	default:
		if elapsed < 6*24*time.Hour {
			return math.NaN()
		}
	}
	return (last.growth(cap) - first.growth(cap)) * 24 / elapsed.Hours()
}

// Paired samples already have the same sampled_at. A directory read may
// be missing, so drive the join from the database series.
const diskPairsSQL = `/* pg_sage */ SELECT d.sampled_at,d.value,t.value-d.value
 FROM sage.runway_samples d
 LEFT JOIN sage.runway_samples t ON t.sampled_at=d.sampled_at
  AND t.kind='disk_used' AND t.subject='cluster'
 WHERE d.kind='database_bytes' AND d.subject='cluster'
  AND d.sampled_at>=now()-interval '192 hours'
 ORDER BY d.sampled_at DESC LIMIT 11521`

func (m *Monitor) readDisk(ctx context.Context, s Snapshot, in *EvalInput) error {
	in.disk = &diskState{}
	if s.WAL == nil || s.WAL.UnreadableDatabases > 0 || !(in.Capacity.Bytes > 0) {
		return nil
	}
	rows, err := m.pool.Query(ctx, diskPairsSQL)
	if err != nil {
		return fmt.Errorf("read disk usage: %w", err)
	}
	defer rows.Close()
	var points []diskPoint
	for rows.Next() {
		var p diskPoint
		var wal *float64
		if err = rows.Scan(&p.at, &p.db, &wal); err != nil {
			return fmt.Errorf("disk sample: %w", err)
		}
		p.wal = math.NaN()
		if wal != nil && *wal >= 0 {
			p.wal = *wal
		}
		points = append(points, p)
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("disk series: %w", err)
	}
	if len(points) == 0 || time.Since(points[0].at) > max(2*m.opts.Interval, time.Hour) {
		return nil
	}
	slices.Reverse(points)
	d := diskReading(points, in.Capacity, s.WAL.MaxWALSize)
	in.disk = &d
	return nil
}
