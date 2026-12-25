package vectorlab

import (
	"context"
	"errors"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

// The legacy source cannot stand in for an unmodified search. Ordinary uses
// the same target, filters, limit and timed fetch as a candidate.
type plannerSource interface {
	ordinary(context.Context, Query) (observation, string, error)
	effective(context.Context) (Variant, error)
}

func distinctInputs(m Manifest) int {
	seen := make(map[string]bool)
	for _, q := range m.Queries {
		// These are the exact float32 values and filter arguments sent to
		// PostgreSQL. Filter validation rejects the separator.
		key := vectorText(q.Vector) + "\x00" + strings.Join(q.Filters, "\x00")
		seen[key] = true
	}
	return len(seen)
}

func validTimedSearch(o observation, k int) error {
	if o.elapsed <= 0 || len(o.rows) > k {
		return errors.New("invalid timed search: require positive time and at most k results")
	}
	return nil
}

func (x *experiment) measureCurrent(ctx context.Context, s source, m Manifest, qi int) (
	observation, error) {
	ps, ok := s.(plannerSource)
	if !ok {
		return observation{}, errors.New("ordinary planner evidence is unavailable")
	}
	o, kind, err := ps.ordinary(ctx, m.Queries[qi])
	if err != nil {
		return observation{}, err
	}
	if err := validTimedSearch(o, m.K); err != nil {
		return observation{}, err
	}
	c := x.report.Comparison
	if c.Trials == 0 {
		active, err := ps.effective(ctx)
		if err != nil {
			return observation{}, err
		}
		if active.validate() != nil {
			return observation{}, errors.New("cannot verify current pgvector search controls")
		}
		active.Name = "current"
		c.Current.Variant = active
	}
	switch kind {
	case "hnsw", "seq_scan", "index", "bitmap":
	default:
		kind = "unknown"
		x.uncertain = "unverified_plan"
	}
	if (kind == "hnsw") != (len(o.indexes) > 0) {
		x.uncertain = "unverified_plan"
	}
	q := &c.Current.Queries[qi]
	if !contains(q.PlanKinds, kind) {
		q.PlanKinds = append(q.PlanKinds, kind)
		sort.Strings(q.PlanKinds)
	}
	relaxed := kind == "hnsw" && c.Current.Variant.IterativeScan == "relaxed_order"
	o.planKind = kind
	return orderedObservation(o, relaxed)
}

func (x *experiment) recordCurrent(m Manifest, qi, repeat int, exact truth, o observation) float64 {
	c := x.report.Comparison
	// Compare the same query's exact IDs and distances across repeats.
	// Normalize interchangeable ties before comparing them. Only keep
	// the current query in memory, and never expose IDs in the report.
	rows := exact.rows[:min(m.K, len(exact.rows))]
	if exact.tieSet != nil {
		rows = exact.tieSet
	}
	rows = slices.Clone(rows)
	slices.SortFunc(rows, func(a, b row) int { return strings.Compare(a.id, b.id) })
	if repeat == 0 {
		x.referenceRows = rows
	} else if !slices.Equal(x.referenceRows, rows) {
		x.uncertain = "unstable_truth"
	}
	if len(exact.tieSet) >= 2*m.K {
		// A capped set can undercount correct tied IDs. A conservative score
		// still describes the sample but cannot justify a settings switch.
		x.uncertain = "tie_limit"
	}
	if len(exact.rows) > m.K+1 || exact.elapsed <= 0 {
		x.uncertain = "unstable_truth"
	}
	c.Trials++
	x.currentLatencies = append(x.currentLatencies, milliseconds(o))
	recall := recordResult(&c.Current, m, qi, exact, o, false)
	x.checkVisibility(exact, o, m.K, recall)
	return recall
}

func (x *experiment) checkVisibility(t truth, o observation, k int, recall float64) {
	// If exact k+1 exhausted the corpus, every returned ID must belong
	// to it. Ordinary sequential and bitmap scans also produce exact
	// neighbors. A mismatch is unreliable evidence, not a retrieval win.
	n := len(t.rows)
	if len(o.rows) > n || n > 0 && n <= k && recall != float64(len(o.rows))/float64(n) {
		x.uncertain = "unstable_truth"
	}
	if (o.planKind == "seq_scan" || o.planKind == "bitmap") && recall != 1 {
		x.uncertain = "unstable_truth"
	}
}

// A performance gain must recur after each query's first pass. Never
// overlook a recall regression, even in a warmup or above the user's floor.
func (d *VariantComparison) pair(current, other observation,
	base, recall, minimum float64, repeat int) {
	if recall < base {
		d.RecallRegressions++
	}
	if repeat == 0 {
		return
	}
	d.WarmPairs++
	if 10*other.elapsed <= 9*current.elapsed {
		d.WarmWins++
	}
	if recall >= minimum && (base < minimum || len(current.rows) < len(other.rows)) {
		d.RecoveredTrials++
	}
}

func sameKnobs(a, b Variant) bool {
	if a.EFSearch != b.EFSearch || a.IterativeScan != b.IterativeScan {
		return false
	}
	// Iterative limits cannot improve a scan when iteration is disabled.
	return a.IterativeScan == "off" || a.maxScanTuples() == b.maxScanTuples() &&
		a.scanMemMultiplier() == b.scanMemMultiplier()
}

func assessVariant(current, v *VariantResult) bool {
	d := v.Comparison
	// Return to the input nanoseconds for the inclusive 100 µs and 10%
	// cutoffs. Floating point subtraction loses 1.0 - 0.9 >= 0.1.
	base := time.Duration(math.Round(current.P95MS * 1e6))
	cost := time.Duration(math.Round(v.P95MS * 1e6))
	d.P95SavingsMS = float64(base-cost) / 1e6
	switch {
	case !v.Qualified:
		d.Reason = "not_qualified"
	case sameKnobs(current.Variant, v.Variant):
		d.Reason = "already_configured"
	case d.RecallRegressions > 0:
		d.Reason = "recall_regression"
	case contains(current.Reasons, "recall_below_target") || contains(current.Reasons, "underfilled"):
		if d.RecoveredTrials < 2 {
			d.Reason = "unconfirmed_recovery"
			return false
		}
		d.Reason = "quality_recovered"
		return true
	case base-cost < 100*time.Microsecond || 10*cost > 9*base:
		d.Reason = "no_material_speedup"
	case 3*d.WarmWins < 2*d.WarmPairs:
		d.Reason = "inconsistent_speedup"
	default:
		d.Reason = "consistent_speedup"
		return true
	}
	return false
}

func (x *experiment) advise(m Manifest, fastest int) {
	c := x.report.Comparison
	qualify(&c.Current, x.currentLatencies, m.MaxP95MS)
	if fastest >= 0 {
		c.FastestQualified = x.report.Variants[fastest].Variant.Name
	}
	best := -1
	for i := range x.report.Variants {
		if assessVariant(&c.Current, &x.report.Variants[i]) && x.faster(i, best) {
			best = i
		}
	}
	c.Decision = "inconclusive"
	switch {
	case contains(c.Current.Reasons, "empty_ground_truth"):
		c.Reason = "empty_ground_truth"
		c.NextStep = "Check filter values and row visibility under the application role."
	case x.uncertain != "":
		c.Reason = x.uncertain
		c.NextStep = "Verify the ordinary plan, exact row counts and distance ties on a clone."
	case c.Trials < 20 || c.DistinctQueries < 3 || m.Repeats < 3:
		c.Reason = "insufficient_samples"
		c.NextStep = "Measure at least 3 distinct inputs, 3 repeats each and 20 pairs overall."
	case best >= 0:
		v := x.report.Variants[best]
		c.Decision, c.Reason = "try_variant", v.Comparison.Reason
		c.NextStep = "Replay the named settings on a clone. Verify recall, p95 and resource use."
		x.report.Recommendation = v.Variant.Name
	case c.Current.Qualified:
		c.Decision, c.Reason = "keep_current", "current_meets_targets"
		c.NextStep = "Keep current settings. No tested variant showed a reliable improvement."
	case fastest < 0:
		c.Reason = "no_qualifying_variant"
		c.NextStep = "Review the failed targets and query plans before testing other settings."
	default:
		c.Reason = "unconfirmed_gain"
		c.NextStep = "Repeat with more representative inputs. Check any paired recall losses."
	}
}
