package backtest

import (
	"fmt"
	"math"
	"slices"

	"github.com/pg-sage/sidecar/internal/baseline"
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
	// Each delta spans the cycle ending at its label. The very first
	// one also needs exactly one preceding snapshot one cycle earlier.
	left := f.previous[0].Add(-f.cycle)
	for _, id := range ids {
		raw := in(src.Intervals(id), left, f.end)
		if len(raw) != len(s[id])+1 || !raw[0].To.Equal(left) {
			return false
		}
		for i, iv := range raw[1:] {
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
// Check complete recurrences and the readings nearest the gap before the
// mechanism read. These checks can only withhold a comparison.
func (f weeklyForecast) withinJobBreak(data weeklyEvidence) string {
	n := int(f.end.Sub(f.start) / f.cycle)
	for _, metric := range []string{"blocks", "time"} {
		for _, id := range f.step.Targets {
			if why := weeklyInterruption(data, []int64{id}, metric, n); why != "" {
				return fmt.Sprintf("query %d %s per call %s", id, metric, why)
			}
		}
		if why := weeklyInterruption(data, f.step.Controls, metric, n); why != "" {
			return "control median " + metric + " per call " + why
		}
	}
	return ""
}

// Centre each query on its own reference cost before taking the control
// median. An expensive but stable control should not outweigh its peers.
func weeklyInterruption(data weeklyEvidence, ids []int64, metric string, n int) string {
	base := make([]float64, len(ids))
	for i, id := range ids {
		c := weeklyPerCall(data.pre[id])
		base[i] = c.blocks
		if metric == "time" {
			base[i] = c.ms
		}
		if !(base[i] > 0) || math.IsInf(base[i], 0) {
			return "has no usable reference"
		}
	}
	pre := weeklyLevels(data.pre, ids, base, metric)
	history := make([]float64, len(pre))
	for i, p := range pre {
		history[i] = p.V
	}
	// A job can be stable throughout each week but have different costs
	// across weeks. Keep the original scan and use within-job variation
	// as a second noise estimate so between-week changes cannot mask a step.
	residuals := slices.Clone(history)
	for at := 0; at < len(residuals); at += n {
		run := residuals[at : at+n]
		if !stableResiduals(run) {
			return "varied within a reference run"
		}
	}
	changed := func(run []verify.Point) bool {
		return levelBreak(run, history) || levelBreak(run, residuals)
	}
	for start := 0; start < len(pre); start += n {
		if changed(pre[start : start+n]) {
			return "shifted within a reference run"
		}
	}
	post := weeklyLevels(data.post, ids, base, metric)
	sample := make([]float64, len(post))
	for i, p := range post {
		sample[i] = p.V
	}
	if !stableResiduals(slices.Clone(sample)) || changed(post) {
		return "changed within the next run"
	}
	return weeklyEdgeShape(history, sample)
}

// A blended reading can be too small for a material change alarm. Compare
// each edge to its own run with that reading held out of both center and
// variation. This only checks consistency with observed fluctuations.
func weeklyEdgeShape(history, next []float64) string {
	n := len(next)
	start := len(history) - n
	older := weeklyVariation(history[:start], n)
	prior := history[start:]
	outside := func(edge float64, rest []float64) bool {
		variation := max(older, weeklyVariation(rest, n))
		delta := math.Abs(edge - weeklyLogMedian(slices.Clone(rest)))
		// Ignore roundoff at the same precision used for the verdict.
		return weeklyPct(math.Exp(delta-verify.CusumConfirmZ*variation)) > 0
	}
	if outside(prior[n-1], prior[:n-1]) {
		return "at the last prior reading differs from the rest of that run"
	}
	if outside(next[0], next[1:]) {
		return "at the first new reading differs from the rest of that run"
	}
	return weeklyMixedEdge(history, next)
}

// A persistent shift can mix calls at either side of a silent gap, in
// at most one observation. Hold both out. Compare prices in linear units
// so the price of a mixed bucket is the call-weighted price of its parts.
// This additional veto cannot resolve two separate changes on the same
// noisy stream. Keep the break, absolute variation and direction checks.
func weeklyMixedEdge(history, next []float64) string {
	n := len(next)
	k := len(history) - n
	if n < 3 || k < 0 || k%n != 0 {
		return "has incomplete runs at the weekly boundary"
	}
	var low, high float64
	for i := 0; i < k; i += n {
		older := weeklyInterior(history[i : i+n])
		low, high = min(low, older.low), max(high, older.high)
	}
	prior := weeklyInterior(history[k : len(history)-1])
	post := weeklyInterior(next[1:])
	a := prior.outside(history[len(history)-1], low, high)
	b := post.outside(next[0], low, high)
	if a && (!b || prior.spread == 0) {
		return "at the last prior reading differs from that run's price range"
	}
	if b && (!a || post.spread == 0) {
		return "at the first new reading differs from that run's price range"
	}
	return ""
}

type weeklyRange struct {
	origin, center, spread float64
	low, high              float64
}

// Compare a job to its own level and variation. Older jobs supply only
// the shape of fluctuations, never their magnitude. Normalize on the
// first interior price to avoid large units dominating the calculation.
func weeklyInterior(logPrices []float64) weeklyRange {
	r := weeklyRange{origin: logPrices[0]}
	low, high, ss := 1.0, 1.0, 0.0
	for i, v := range logPrices {
		price := math.Exp(v - r.origin)
		low, high = min(low, price), max(high, price)
		delta := price - r.center
		r.center += delta / float64(i+1)
		ss += delta * (price - r.center)
	}
	r.spread = math.Sqrt(ss / float64(len(logPrices)))
	if r.spread > 0 {
		r.low = (low - r.center) / r.spread
		r.high = (high - r.center) / r.spread
	}
	return r
}

func (r weeklyRange) outside(edge, low, high float64) bool {
	price := math.Exp(edge - r.origin)
	bottom := r.center + r.spread*min(low, r.low)
	top := r.center + r.spread*max(high, r.high)
	if !(top > 0 && price > 0) || math.IsInf(price, 0) || math.IsInf(top, 0) {
		return true
	}
	return (bottom > 0 && weeklyPct(price/bottom) < 0) || weeklyPct(price/top) > 0
}

// Use successive log differences within runs only. They retain alternating
// noise even when the median absolute deviation is zero. A complete slot
// has at least three readings, leaving at least one difference per side.
func weeklyVariation(values []float64, width int) float64 {
	diffs := make([]float64, 0, len(values))
	for i := 1; i < len(values); i++ {
		if i%width != 0 {
			diffs = append(diffs, math.Abs(values[i]-values[i-1]))
		}
	}
	return weeklyLogMedian(diffs)
}

// Values are already in log space. Sort scratch data only.
func weeklyLogMedian(values []float64) float64 {
	slices.Sort(values)
	return (values[len(values)/2] + values[(len(values)-1)/2]) / 2
}

// Subtract a job's median log cost. A single cycle at a different level
// may be too short for a change alarm. If the cycle and the median could
// already show a material change in either order, there is no stable
// level to attribute to the action. This can only withhold a comparison.
func stableResiduals(values []float64) bool {
	ref := baseline.Robust(values, 0)
	if !ref.OK || ref.N != len(values) {
		return false
	}
	for i := range values {
		values[i] -= ref.Median
		delta := math.Abs(values[i])
		gain := math.Round(-math.Expm1(-delta)*100*1e6) / 1e6
		rise := math.Round(math.Expm1(delta)*100*1e6) / 1e6
		if gain >= placeboCriterion.MinGainPct || rise > placeboCriterion.RegressPct {
			return false
		}
	}
	return true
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
		points[i] = verify.Point{At: at.Start, V: weeklyLogMedian(values)}
	}
	return points
}

// Keep the original full and prefix scans. A transition can trigger alarms
// from both ends without either scan locating an interior cut. For a full
// alarm also compare the two fixed halves using the same median shift test
// as verify.levelShift. This veto cannot select a new estimation window.
func levelBreak(points []verify.Point, history []float64) bool {
	cp := verify.ScanChangepoint(points, history)
	n := len(points) - 1
	if !cp.Scanned || cp.Fired || (len(points)%2 == 0 && n >= verify.MinCusumBuckets &&
		verify.ScanChangepoint(points[:n], history).Fired) {
		return true
	}
	half := len(points) / 2
	if cp.Stat <= verify.CusumH || half < verify.MinCusumBuckets {
		return false
	}
	center := func(run []verify.Point) float64 {
		x := make([]float64, len(run))
		for i, p := range run {
			x[i] = p.V
		}
		return baseline.Robust(x, 0).Median
	}
	shift := center(points[len(points)-half:]) - center(points[:half])
	se := 1.2533 * cp.Scale * math.Sqrt(2/float64(half))
	return math.Abs(shift/se) >= verify.CusumConfirmZ
}
