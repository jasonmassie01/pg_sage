package changeplan

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

type counterReader interface {
	Window(context.Context, []int64, time.Time, time.Time, time.Duration) (verify.CounterWindow, error)
}

// The plan_step row is the durable watch. The same row is verified against
// the live approval before reading counters, including after a leader change.
// Generic safety vetoes stand. A healthy verdict needs independent evidence.
func (d *DBVerdicts) VerdictForStep(ctx context.Context, s Step, now time.Time) (
	ActionVerdict, error) {
	if s.Runtime.ActionLogID == nil {
		return ActionVerdict{}, fmt.Errorf("missing action ID")
	}
	v, err := d.Verdict(ctx, *s.Runtime.ActionLogID)
	if err != nil || (v.Verdict != "improved" && v.Verdict != "neutral") ||
		v.ActionOutcome == "reverted" || v.ActionOutcome == "rolled_back" {
		return v, err
	}
	// A positive comparison can race a later action failure or rollback.
	// Neither a neutral nor an improved reading clears a failed lifecycle.
	if v.ActionOutcome != "success" && v.ActionOutcome != "monitoring" {
		v.Verdict = verify.OutcomeUnverifiable
		v.Detail = map[string]any{"reason": "conflicting action state: " + v.ActionOutcome}
		return v, nil
	}
	var judged ActionVerdict
	if s.Metric == MetricReadback {
		judged, err = d.judgeReadback(ctx, s, now)
	} else {
		judged, err = measureTargets(ctx, d.counters, s, now)
	}
	judged.ActionOutcome = v.ActionOutcome
	if judged.Detail != nil {
		judged.Detail["general_verdict"] = v.Verdict
	}
	return judged, err
}

func (d *DBVerdicts) judgeReadback(ctx context.Context, s Step, now time.Time) (
	ActionVerdict, error) {
	name, value, ok := settingTarget(s)
	if !ok || len(s.Guardrails) > 0 {
		return insufficient(now, "unsupported setting predicate"), nil
	}
	s.Landing = &Landing{Setting: name, Value: value}
	pool, done, err := d.readbackPool(ctx, s)
	if err != nil {
		return ActionVerdict{}, err
	}
	defer done()
	read, err := NewDBLandings(pool).CheckLanding(ctx, s, now)
	if err != nil {
		return ActionVerdict{}, err
	}
	if !read.Landed {
		return insufficient(now, "the approved value was not observed"), nil
	}
	return ActionVerdict{Verdict: "improved", DecidedAt: &now,
		Detail: map[string]any{"readback": read.Detail, "at": read.At}}, nil
}

func insufficient(now time.Time, why string) ActionVerdict {
	return ActionVerdict{Verdict: "insufficient_evidence", DecidedAt: &now,
		Detail: map[string]any{"reason": why}}
}

// Compare equal windows, bounded by 30 minutes and the approved deadline.
// Each targeted statement must meet both floors on both sides. One protected
// metric breach vetoes a pooled improvement, even on a low-volume statement.
func measureTargets(ctx context.Context, c counterReader, s Step, now time.Time) (
	ActionVerdict, error) {
	if s.Runtime.ExecutedAt == nil || len(s.TargetQueryIDs) == 0 || c == nil {
		return insufficient(now, "missing execution time, target or counter reader"), nil
	}
	cut := *s.Runtime.ExecutedAt
	span := min(DefaultOperatorWindow, time.Duration(s.DeadlineMinutes)*time.Minute)
	if !now.After(cut) || span <= 0 {
		return ActionVerdict{}, nil
	}
	end := minTime(now, cut.Add(span))
	before, err := c.Window(ctx, s.TargetQueryIDs, cut.Add(-span), cut, time.Minute)
	if err != nil {
		return ActionVerdict{}, fmt.Errorf("read plan baseline: %w", err)
	}
	after, err := c.Window(ctx, s.TargetQueryIDs, cut, end, time.Minute)
	if err != nil {
		return ActionVerdict{}, fmt.Errorf("read plan observation: %w", err)
	}
	if len(before.Series) == 0 && s.ExpectedSource == SourceNone &&
		s.OnUnverifiable != "" && len(s.Guardrails) == 0 {
		return ActionVerdict{Verdict: "unverifiable", DecidedAt: &now, noBaseline: true,
			Detail: map[string]any{"reason": "no pre-change observations exist for these targets"}}, nil
	}
	if before.EpochBreak || after.EpochBreak {
		return insufficient(now, "statistics epoch changed"), nil
	}
	// An approved minimum is part of the plan hash. Quiet minutes never
	// reduce it. Compare both sides only when the observation window closes.
	if end.Before(cut.Add(span)) {
		return ActionVerdict{}, nil
	}
	v := compareTargets(s.WithDefaults(), before.Series, after.Series, now)
	v.Detail["from"], v.Detail["cut"], v.Detail["to"] = cut.Add(-span), cut, end
	return v, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

type targetSummary struct {
	Calls   int64   `json:"calls"`
	Samples int     `json:"samples"`
	Blocks  float64 `json:"blocks_per_call"`
	Time    float64 `json:"time_per_call_ms"`
}

func summaryOf(rows []verify.Bucket, minima MinEvidence) (targetSummary, bool) {
	var t targetSummary
	for _, row := range rows {
		if row.Calls <= 0 {
			continue
		}
		t.Calls += row.Calls
		t.Blocks += row.Blocks
		t.Time += row.TotalMs
		t.Samples++
	}
	if t.Calls < minima.MinCalls || t.Samples < minima.MinSamples {
		return t, false
	}
	t.Time /= float64(t.Calls)
	t.Blocks /= float64(t.Calls)
	return t, true
}

func delta(a, b targetSummary, m Metric) (float64, bool) {
	x, y := a.Blocks, b.Blocks
	switch m {
	case MetricTimePerCall:
		x, y = a.Time, b.Time
	case MetricBlocksPerCall:
	default:
		return 0, false
	}
	if x <= 0 || y < 0 {
		return 0, false
	}
	pct := 100 * (y - x) / x
	return pct, !math.IsInf(pct, 0) && !math.IsNaN(pct)
}

func compareTargets(s Step, before, after verify.Series, now time.Time) ActionVerdict {
	result := "improved"
	measurements := map[string]any{}
	detail := map[string]any{"targets": measurements}
	for _, id := range s.TargetQueryIDs {
		a, okA := summaryOf(before[id], s.MinEvidence)
		b, okB := summaryOf(after[id], s.MinEvidence)
		if !okA || !okB {
			detail["reason"] = fmt.Sprintf("insufficient samples for query %d", id)
			continue
		}
		row := map[string]any{"before": a, "after": b, "metric": s.Metric}
		measurements[fmt.Sprint(id)] = row
		for _, g := range s.Guardrails {
			change, ok := delta(a, b, g.Metric)
			if !ok {
				detail["reason"] = "missing or unsupported protected metric"
			} else if change > g.MaxRegressPct+1e-9 {
				row["breach"], row["breach_pct"] = g.Metric, change
				result = "regressed"
			}
		}
		pct, ok := delta(a, b, s.Metric)
		if !ok {
			detail["reason"] = "missing or unsupported primary metric"
			continue
		}
		row["change_pct"] = pct
		if s.ExpectedDirection == DirectionUp {
			pct = -pct
		}
		switch {
		case pct > regressPct(s):
			result = "regressed"
		case result == "regressed":
			continue
		case pct >= 0 || s.ExpectedDirection == DirectionNone ||
			(s.ExpectedPct != nil && -pct < *s.ExpectedPct):
			result = "neutral"
		}
	}
	if detail["reason"] != nil && result != "regressed" {
		result = "insufficient_evidence"
	}
	return ActionVerdict{Verdict: result, DecidedAt: &now, Detail: detail}
}
