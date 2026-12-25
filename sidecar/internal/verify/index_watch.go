package verify

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// The role set is fixed at admission. History contains no query text in this watch.
type indexActivityReader interface {
	indexActivity(context.Context, string, time.Time) (int64, bool, error)
}

const indexActivitySQL = `/* pg_sage verification */
SELECT CASE WHEN d.stats_reset > $2 THEN -1 ELSE COALESCE(i.idx_scan,-1) END,
 pg_catalog.pg_is_in_recovery() OR EXISTS(SELECT FROM pg_catalog.pg_stat_replication)
 OR EXISTS(SELECT FROM pg_catalog.pg_replication_slots WHERE slot_type='physical')
FROM pg_catalog.pg_stat_database d
LEFT JOIN pg_catalog.pg_stat_all_indexes i ON i.indexrelid=pg_catalog.to_regclass($1)
WHERE d.datname=current_database()`

func (s *PostgresObservationSource) indexActivity(ctx context.Context, name string, at time.Time) (
	int64, bool, error) {
	var n int64
	var standby bool
	err := s.queryer.QueryRow(ctx, indexActivitySQL, name, at).Scan(&n, &standby)
	if err != nil {
		return -1, true, fmt.Errorf("read new index activity: %w", err)
	}
	return n, standby, nil
}

func indexSample(buckets []Bucket) IndexSample {
	iv := make([]Interval, 0, len(buckets))
	var blocks float64
	for _, b := range buckets {
		if b.Calls <= 0 || !finiteNonNeg(b.Blocks) || !finiteNonNeg(b.TotalMs) {
			return IndexSample{}
		}
		iv = append(iv, Interval{Calls: b.Calls, TotalMs: b.TotalMs})
		blocks += b.Blocks
	}
	m := Summarize(iv)
	if m.Samples <= 0 {
		return IndexSample{}
	}
	return IndexSample{int64(m.Samples), m.AverageLatency.Seconds() * 1000,
		m.StdErr.Seconds() * 1000, blocks / float64(m.Samples), m.Buckets}
}

// Bound both windows identically on a late resume. Never use a partial
// epoch, and never ask the history reader for an empty ID list (= all SQL).
func (e *Engine) indexLook(ctx context.Context, w WatchState, now time.Time) (IndexLook, error) {
	at := w.ExecutedAt
	span := min(w.Window, now.Sub(at))
	l := IndexLook{Valid: true, Scans: -1, ReplicaUseUnknown: true, Purpose: w.Criterion.Purpose,
		Hours: span.Hours(), Age: now.Sub(at).Hours(), FullDay: span >= 24*time.Hour}
	if e.v2 == nil {
		return l, errors.New("statement counters unavailable")
	}
	var ids []int64
	for id := range w.Criterion.IndexRoles {
		ids = append(ids, id)
	}
	if len(ids) == 0 || span <= 0 {
		return l, nil
	}
	slices.Sort(ids)
	reader, ok := e.v2.Mechanisms.(indexActivityReader)
	if !ok {
		return l, errors.New("index activity unavailable")
	}
	n, replica, err := reader.indexActivity(ctx, w.IndexName, at)
	if err != nil {
		return l, err
	}
	l.Scans, l.ReplicaUseUnknown = n, replica
	before, err := e.v2.Counters.Window(ctx, ids, at.Add(-span), at, 0)
	if err != nil {
		return l, fmt.Errorf("before building index: %w", err)
	}
	after, err := e.v2.Counters.Window(ctx, ids, at, at.Add(span), 0)
	if err != nil {
		return l, fmt.Errorf("after building index: %w", err)
	}
	if before.EpochBreak || after.EpochBreak {
		l.Scans = -1
		return l, nil
	}
	used := e.indexPlans(ctx, w, ids, at.Add(span))
	for _, id := range ids {
		l.Stmts = append(l.Stmts, IndexStmt{QueryID: id, UsesIndex: slices.Contains(used, id), Role: w.Criterion.IndexRoles[id],
			Before: indexSample(before.Series[id]), After: indexSample(after.Series[id])})
	}
	return l, nil
}

// Retain without credit when the index has not been used. A 72-hour
// sample cannot rule out a weekly task or a reader that disconnected.
// Only the pre-existing, identity-checked recovery path can roll back harm.
func indexVerdict(w WatchState, l IndexLook) Verdict {
	d := DecideIndex(l)
	v := Verdict{Reason: d.Reason, Window: w.Window, Status: "unverifiable",
		Retain: true, Outcome: OutcomeInsufficient, Evidence: map[string]any{
			"index_decision": d, "index_look": l, "comparison": indexMeans(l)}}
	for _, s := range l.Stmts {
		if s.Role == RoleBeneficiary {
			v.Samples += int(s.After.Calls)
		}
	}
	switch d.Reason {
	case ReasonInvalid, ReasonHurt:
		v.Status, v.Retain, v.Revert = "reverted", false, true
		v.Outcome = OutcomeRegressed
		if d.Reason == ReasonInvalid {
			v.Outcome = OutcomeUnverifiable
		}
	case ReasonHelped:
		v.Status, v.Outcome = "success", OutcomeImproved
		delta := -d.GainPct
		v.ObservedPct = &delta
	case ReasonNotUsed, ReasonNoClearEffect:
		v.Outcome = OutcomeNeutral
	case ReasonChecking:
		next := min(2*w.Window, w.Criterion.HardMax)
		if next > w.Window && l.Age < w.Criterion.HardMax.Hours() {
			v.Window, v.NextEvaluationAt = next, w.ExecutedAt.Add(next)
			v.Status, v.Retain, v.Outcome = "extended", false, ""
		} else {
			v.Reason = ReasonNotMeasurable
		}
	}
	return v
}

func (e *Engine) watchIndex(ctx context.Context, w WatchState, obs observations) (Verdict, error) {
	now := e.options.Now()
	if now.Before(w.ExecutedAt.Add(w.Window)) {
		return Verdict{Window: w.Window, NextEvaluationAt: w.ExecutedAt.Add(w.Window),
			Status: "extended", Reason: ReasonChecking}, nil
	}
	look, err := e.indexLook(ctx, w, now)
	if err != nil {
		return e.retryVerdict(ctx, w, err), nil
	}
	v := indexVerdict(w, look)
	v.Evidence["write_signal"] = writeSignal(w, obs, false)
	if len(w.Criterion.TargetIDs) == 0 {
		return v, nil
	}
	// Shadow remains observational. An explicit method choice still governs.
	return e.withV2(ctx, w, obs, v), nil
}

func (e *Engine) indexPlans(ctx context.Context, w WatchState, ids []int64, to time.Time) []int64 {
	m, err := e.v2.Mechanisms.CheckMechanism(ctx, MechanismInput{
		Class: MechanismIndexCreate, Index: w.IndexName, Targets: ids,
		ExecutedAt: w.ExecutedAt, Cycle: e.v2.Cycle}, to)
	// The scan counter remains usable when plans were never collected.
	if err != nil {
		return nil
	}
	return m.Counted
}

func indexMeans(l IndexLook) map[string]any {
	var before, after, calls float64
	for _, s := range l.Stmts {
		if s.Role != RoleBeneficiary || !s.measured() {
			continue
		}
		n := float64(s.After.Calls)
		before += s.Before.MeanMs * n
		after += s.After.MeanMs * n
		calls += n
	}
	if calls == 0 {
		return nil
	}
	return map[string]any{
		"before": map[string]any{"mean_ms": before / calls},
		"after":  map[string]any{"mean_ms": after / calls},
	}
}
