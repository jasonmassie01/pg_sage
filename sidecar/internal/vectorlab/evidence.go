package vectorlab

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
)

type source interface {
	observe(context.Context, Query, *Variant) (observation, error)
	boundary(context.Context, Query, float64) ([]row, error)
}

type experiment struct {
	report           Report
	latencies        [][]float64
	exactLatencies   []float64
	tiedQueries      map[int]bool
	currentLatencies []float64
	uncertain        string
	referenceRows    []row
}

// truth is the exact answer for one query: the k+1 nearest rows and, when the
// k-th distance (bound) is tied, every row at or nearer than it (at most 2k).
type truth struct {
	observation
	tieSet []row
	bound  float64
}

func runExperiment(ctx context.Context, s source, m Manifest) (Report, error) {
	if err := m.Validate(); err != nil {
		return Report{}, err
	}
	x := newExperiment(m)
	for qi := range m.Queries {
		for repeat := range m.Repeats {
			if err := x.trial(ctx, s, m, qi, repeat); err != nil {
				return Report{}, err
			}
		}
	}
	return x.finish(m), nil
}

func (x *experiment) trial(ctx context.Context, s source, m Manifest, qi, repeat int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q := m.Queries[qi]
	var current observation
	var err error
	if m.ComparePlanner {
		current, err = x.measureCurrent(ctx, s, m, qi)
		if err != nil {
			return fmt.Errorf("ordinary query %d: %w", qi, err)
		}
	}
	exact, err := measureTruth(ctx, s, m, q)
	if err != nil {
		return fmt.Errorf("exact query %d: %w", qi, err)
	}
	x.exactLatencies = append(x.exactLatencies, milliseconds(exact.observation))
	if exact.tieSet != nil {
		x.tiedQueries[qi] = true
	}
	var baseline float64
	if m.ComparePlanner {
		baseline = x.recordCurrent(m, qi, repeat, exact, current)
	}
	for offset := range m.Variants {
		vi := (qi + repeat + offset) % len(m.Variants)
		if err := ctx.Err(); err != nil {
			return err
		}
		observed, err := measureCandidate(ctx, s, q, &m.Variants[vi])
		if err != nil {
			return fmt.Errorf("candidate query %d: %w", qi, err)
		}
		v := &x.report.Variants[vi]
		recall := recordResult(v, m, qi, exact, observed, true)
		x.latencies[vi] = append(x.latencies[vi], milliseconds(observed))
		if m.ComparePlanner {
			if err := validTimedSearch(observed, m.K); err != nil {
				return err
			}
			x.checkVisibility(exact, observed, m.K, recall)
			v.Comparison.pair(current, observed, baseline, recall, m.MinRecall, repeat)
		}
	}
	return ctx.Err()
}

func measureTruth(ctx context.Context, s source, m Manifest, q Query) (truth, error) {
	exact, err := s.observe(ctx, q, nil)
	if err != nil {
		return truth{}, err
	}
	if err := checkRows(exact.rows); err != nil {
		return truth{}, err
	}
	result := truth{observation: exact}
	if len(exact.rows) <= m.K || exact.rows[m.K-1].distance != exact.rows[m.K].distance {
		return result, nil
	}
	result.bound = exact.rows[m.K-1].distance
	result.tieSet, err = s.boundary(ctx, q, result.bound)
	if err != nil {
		return truth{}, fmt.Errorf("boundary tie rows: %w", err)
	}
	if err := checkTieSet(result.tieSet, m.K, result.bound); err != nil {
		return truth{}, err
	}
	return result, nil
}

// measureCandidate runs one variant. relaxed_order may return rows out of
// distance order by design, so they are re-sorted before the order check.
func measureCandidate(
	ctx context.Context, s source, q Query, v *Variant,
) (observation, error) {
	observed, err := s.observe(ctx, q, v)
	if err != nil {
		return observation{}, err
	}
	return orderedObservation(observed, v.IterativeScan == "relaxed_order")
}

func orderedObservation(observed observation, relaxed bool) (observation, error) {
	if relaxed {
		observed.rows = append([]row(nil), observed.rows...)
		sort.SliceStable(observed.rows, func(i, j int) bool {
			return observed.rows[i].distance < observed.rows[j].distance
		})
	}
	return observed, checkRows(observed.rows)
}

func newExperiment(m Manifest) *experiment {
	raw, _ := json.Marshal(m) // Validation precedes this; no nonfinite numbers remain.
	sum := sha256.Sum256(raw)
	x := &experiment{
		report: Report{FormatVersion: 2, ManifestSHA256: hex.EncodeToString(sum[:]),
			QueryCount: len(m.Queries), Repeats: m.Repeats,
			Scope: "advisory warm-cache experiment; sample evidence, not production certification"},
		latencies:   make([][]float64, len(m.Variants)),
		tiedQueries: make(map[int]bool),
	}
	for _, v := range m.Variants {
		result := newResult(m, v)
		if m.ComparePlanner {
			result.Comparison = &VariantComparison{}
		}
		x.report.Variants = append(x.report.Variants, result)
	}
	if m.ComparePlanner {
		x.report.FormatVersion = 3
		x.report.Scope = "Paired searches in one read-only snapshot under common lab limits."
		x.report.Comparison = &PlannerComparison{Current: newResult(m, Variant{}),
			DistinctQueries: distinctInputs(m)}
	}
	return x
}

func newResult(m Manifest, v Variant) VariantResult {
	result := VariantResult{Variant: v, MinRecall: 1, Reasons: []string{}}
	for _, q := range m.Queries {
		result.Queries = append(result.Queries, QueryResult{QueryID: q.ID, MinRecall: 1})
	}
	return result
}

func recordResult(result *VariantResult, m Manifest, qi int, exact truth,
	observed observation, requireHNSW bool) float64 {
	q := &result.Queries[qi]
	count := min(m.K, len(exact.rows))
	q.TruthCount = count
	q.Ambiguous = q.Ambiguous || exact.tieSet != nil
	if count == 0 {
		addReason(result, "empty_ground_truth")
	}
	if len(observed.rows) < count {
		q.Underfilled++
		addReason(result, "underfilled")
	}
	recall := recallAgainst(exact.rows[:count], observed.rows, count)
	if exact.tieSet != nil {
		recall = tieRecall(exact.tieSet, observed.rows, m.K, exact.bound)
	}
	q.MinRecall = min(q.MinRecall, recall)
	result.MinRecall = min(result.MinRecall, recall)
	if recall < m.MinRecall {
		addReason(result, "recall_below_target")
	}
	if requireHNSW && len(observed.indexes) == 0 {
		addReason(result, "hnsw_not_used")
	}
	for _, index := range observed.indexes {
		if !contains(q.IndexNames, index) {
			q.IndexNames = append(q.IndexNames, index)
		}
	}
	sort.Strings(q.IndexNames)
	return recall
}

func (x *experiment) finish(m Manifest) Report {
	x.report.ExactP95MS = percentile95(x.exactLatencies)
	x.report.AmbiguousBoundaryTies = len(x.tiedQueries)
	best := -1
	for i := range x.report.Variants {
		v := &x.report.Variants[i]
		qualify(v, x.latencies[i], m.MaxP95MS)
		if v.Qualified && x.faster(i, best) {
			best = i
		}
	}
	if m.ComparePlanner {
		x.advise(m, best)
	} else if best >= 0 {
		x.report.Recommendation = x.report.Variants[best].Variant.Name
	}
	return x.report
}

func qualify(v *VariantResult, times []float64, limit float64) {
	v.P95MS = percentile95(times)
	if v.P95MS > limit {
		addReason(v, "latency_above_target")
	}
	v.Qualified = len(v.Reasons) == 0
	sort.Strings(v.Reasons)
}

func (x *experiment) faster(i, best int) bool {
	if best < 0 {
		return true
	}
	a, b := x.report.Variants[i], x.report.Variants[best]
	return a.P95MS < b.P95MS || a.P95MS == b.P95MS && a.Variant.Name < b.Variant.Name
}

func checkRows(rows []row) error {
	seen := make(map[string]bool)
	for i, r := range rows {
		if r.id == "" || seen[r.id] || !finite(r.distance) ||
			(i > 0 && r.distance < rows[i-1].distance) {
			return errors.New("invalid result: require unique nonempty IDs and finite ordered distances")
		}
		seen[r.id] = true
	}
	return nil
}

// checkTieSet verifies the boundary rows agree with the exact baseline: valid
// rows, none beyond the k-th distance, fewer than k strictly nearer, and at
// least the k+1 already seen.
func checkTieSet(rows []row, k int, bound float64) error {
	if err := checkRows(rows); err != nil {
		return err
	}
	if len(rows) <= k || rows[len(rows)-1].distance > bound || rows[k-1].distance != bound {
		return errors.New("invalid boundary tie rows: disagree with the exact baseline")
	}
	return nil
}

// tieRecall scores a candidate against a tie at the k-th distance. Every row
// strictly nearer than bound belongs in any correct top k; the tied rows may
// fill only the places left after them. So a tied row can stand in for
// another tied row, never for a missed nearer one.
func tieRecall(ties, candidate []row, k int, bound float64) float64 {
	nearer, tied := make(map[string]bool), make(map[string]bool)
	for _, r := range ties {
		if r.distance < bound {
			nearer[r.id] = true
		} else {
			tied[r.id] = true
		}
	}
	nearerHits, tiedHits := 0, 0
	for _, r := range candidate {
		switch {
		case nearer[r.id]:
			nearerHits++
		case tied[r.id]:
			tiedHits++
		}
	}
	matches := nearerHits + min(tiedHits, k-len(nearer))
	return min(1, float64(matches)/float64(k))
}

// recallAgainst is the share of k answers found in the truth rows.
func recallAgainst(accepted, candidate []row, k int) float64 {
	if k == 0 {
		return 0
	}
	ids := make(map[string]bool, len(accepted))
	for _, r := range accepted {
		ids[r.id] = true
	}
	matches := 0
	for _, r := range candidate {
		if ids[r.id] {
			matches++
			delete(ids, r.id)
		}
	}
	return min(1, float64(matches)/float64(k))
}

func percentile95(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	return sorted[int(math.Ceil(float64(len(sorted))*.95))-1]
}

func addReason(result *VariantResult, reason string) {
	if !contains(result.Reasons, reason) {
		result.Reasons = append(result.Reasons, reason)
	}
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func milliseconds(o observation) float64 { return float64(o.elapsed) / 1e6 }
