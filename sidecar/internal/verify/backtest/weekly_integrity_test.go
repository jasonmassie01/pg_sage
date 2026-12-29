package backtest

import (
	"fmt"
	"math"
	"slices"

	"github.com/pg-sage/sidecar/internal/verify"
)

// This offline observer requires the underlying collector cycles. A filled
// bucket alone cannot distinguish a single end label from a duplicate or
// a late sample. Match the raw deltas to the exact series being judged.
func (f weeklyForecast) matchingCycles(h History, s verify.Series, ids []int64) bool {
	src, ok := h.(interface{ Intervals(int64) []Interval })
	if !ok {
		return false
	}
	for _, id := range ids {
		raw := in(src.Intervals(id), f.previous[0], f.end)
		if len(raw) != len(s[id]) {
			return false
		}
		for i, iv := range raw {
			b := s[id][i]
			if !iv.To.Equal(b.Start) || iv.Calls != b.Calls || iv.Rows != b.Rows ||
				float64(iv.Blocks) != b.Blocks || iv.Ms != b.TotalMs {
				return false
			}
		}
	}
	return true
}

// A change inside one job can precede the action or follow it by days.
// Check each complete recurrence on its own, with the same robust scale
// and confirmation rule as the live verifier. This can only veto a verdict.
func (f weeklyForecast) withinJobBreak(data weeklyEvidence) string {
	n := int(f.end.Sub(f.start) / f.cycle)
	for _, metric := range []string{"blocks", "time"} {
		for _, id := range f.step.Targets {
			if interrupted(data, []int64{id}, metric, n) {
				return fmt.Sprintf("query %d changed %s per call during a weekly run", id, metric)
			}
		}
		if interrupted(data, f.step.Controls, metric, n) {
			return "control median changed " + metric + " per call during a weekly run"
		}
	}
	return ""
}

// Centre each query on its own reference cost before taking the control
// median. An expensive but stable control should not outweigh its peers.
func interrupted(data weeklyEvidence, ids []int64, metric string, n int) bool {
	base := make([]float64, len(ids))
	for i, id := range ids {
		c := weeklyPerCall(data.pre[id])
		base[i] = c.blocks
		if metric == "time" {
			base[i] = c.ms
		}
		if !(base[i] > 0) || math.IsInf(base[i], 0) {
			return true
		}
	}
	pre := weeklyLevels(data.pre, ids, base, metric)
	history := make([]float64, len(pre))
	for i, p := range pre {
		history[i] = p.V
	}
	for start := 0; start < len(pre); start += n {
		if levelBreak(pre[start:start+n], history) {
			return true
		}
	}
	return levelBreak(weeklyLevels(data.post, ids, base, metric), history)
}

func weeklyLevels(s verify.Series, ids []int64, base []float64, metric string) []verify.Point {
	points := make([]verify.Point, len(s[ids[0]]))
	values := make([]float64, len(ids))
	for i, at := range s[ids[0]] {
		for k, id := range ids {
			b := s[id][i]
			value := b.Blocks
			if metric == "time" {
				value = b.TotalMs
			}
			values[k] = math.Log(value) - math.Log(float64(b.Calls)) - math.Log(base[k])
		}
		slices.Sort(values)
		m := len(ids) / 2
		points[i] = verify.Point{At: at.Start, V: (values[m] + values[(len(ids)-1)/2]) / 2}
	}
	return points
}

// With two equal halves both CUSUM passes can start at the first
// reading. The odd prefix breaks this tie, as in the original post scan.
func levelBreak(points []verify.Point, history []float64) bool {
	cp := verify.ScanChangepoint(points, history)
	n := len(points) - 1
	return !cp.Scanned || cp.Fired || (len(points)%2 == 0 && n >= verify.MinCusumBuckets &&
		verify.ScanChangepoint(points[:n], history).Fired)
}
