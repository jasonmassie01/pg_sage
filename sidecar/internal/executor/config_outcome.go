package executor

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/pgconf"
	"github.com/pg-sage/sidecar/internal/verify"
)

// Outcome metrics: the signal a config change is meant to move. A change
// is improved only when its metric moved the right way over the monitor
// window (G-P0-1); Phase 1.3 judges it improved/neutral/regressed/insufficient.
const (
	metricTempSpills = "temp_spills" // work_mem: temp files per second
	metricDeadTuples = "dead_tuples" // autovacuum knobs: dead-tuple ratio
	metricHotUpdates = "hot_updates" // fillfactor: share of HOT updates
	// max_wal_size, checkpoint_timeout: requested share of checkpoints
	metricRequestedCheckpoints = "requested_checkpoints"
)

const (
	minExpectedSpills = 3    // fewer expected temp files cannot show a drop
	spillDropFactor   = 0.5  // observed spills must be at most half of expected
	spillRiseFactor   = 2.0  // observed spills at least double expected: regressed
	deadRatioFactor   = 0.8  // dead-tuple ratio must fall by at least 20%
	minWindowUpdates  = 100  // updates needed to judge a HOT ratio
	hotRatioGain      = 0.05 // HOT share must rise by 5 points
	judgeEpsilon      = 1e-9
)

// outcomeBaseline is the metric's counters at apply time, stored in
// before_state so a resumed monitor judges the same baseline.
type outcomeBaseline struct {
	RoleOID    int                `json:"role_oid,omitempty"`
	Statements []int64            `json:"statements,omitempty"`
	Metric     string             `json:"metric"`
	Table      string             `json:"table,omitempty"`
	At         time.Time          `json:"at"`
	Counters   map[string]float64 `json:"counters"`
}

// outcomeMetricFor names the metric a change targets ("" = none).
func outcomeMetricFor(c *configChange) (metric, table string) {
	if c == nil {
		return "", ""
	}
	if c.kind == configKindGUC || c.kind == configKindDatabaseGUC {
		switch {
		case c.guc.Name == "work_mem":
			return metricTempSpills, ""
		case vacuumKnob(c.guc.Name):
			return metricDeadTuples, ""
		case c.guc.Name == "max_wal_size" || c.guc.Name == "checkpoint_timeout":
			return metricRequestedCheckpoints, ""
		}
		return "", ""
	}
	for _, opt := range c.table.Options {
		base, _ := pgconf.ReloptionBaseKey(opt.Key)
		if vacuumKnob(base) {
			return metricDeadTuples, c.table.Table
		}
		if base == "fillfactor" {
			return metricHotUpdates, c.table.Table
		}
	}
	return "", ""
}

func vacuumKnob(name string) bool {
	return strings.HasPrefix(name, "autovacuum_vacuum_")
}

// outcomeQueries read each metric's counters; $1 is the table, if any.
var outcomeQueries = map[string]string{
	metricTempSpills: `/* pg_sage executor */ SELECT temp_files::float8, temp_files::float8 /
		GREATEST(EXTRACT(EPOCH FROM now() - COALESCE(stats_reset,
		pg_postmaster_start_time())), 1)::float8
		FROM pg_stat_database WHERE datname = current_database()`,
	metricDeadTuples + ":table": `/* pg_sage executor */ SELECT n_dead_tup::float8,
		n_live_tup::float8, autovacuum_count::float8
		FROM pg_stat_user_tables WHERE relid = to_regclass($1)`,
	metricDeadTuples: `/* pg_sage executor */ SELECT COALESCE(sum(n_dead_tup), 0)::float8,
		COALESCE(sum(n_live_tup), 0)::float8, COALESCE(sum(autovacuum_count), 0)::float8
		FROM pg_stat_user_tables`,
	metricHotUpdates + ":table": `/* pg_sage executor */ SELECT n_tup_upd::float8,
		n_tup_hot_upd::float8 FROM pg_stat_user_tables WHERE relid = to_regclass($1)`,
	checkpointCountersKey14: checkpointCountersSQL14,
	checkpointCountersKey17: checkpointCountersSQL17,
}

var outcomeColumns = map[string][]string{
	metricTempSpills:           {"temp_files", "rate_per_sec"},
	metricDeadTuples:           {"n_dead_tup", "n_live_tup", "autovacuum_count"},
	metricHotUpdates:           {"n_tup_upd", "n_tup_hot_upd"},
	metricRequestedCheckpoints: {"requested", "timed", "epoch"},
}

// readOutcomeCounters reads the metric's counters now.
func readOutcomeCounters(
	ctx context.Context, pool *pgxpool.Pool, metric, table string,
) (map[string]float64, error) {
	key, args := metric, []any{}
	if table != "" {
		key, args = metric+":table", []any{table}
	}
	if metric == metricRequestedCheckpoints {
		var err error
		if key, err = checkpointCountersKey(ctx, pool); err != nil {
			return nil, err
		}
	}
	query, ok := outcomeQueries[key]
	cols := outcomeColumns[metric]
	if !ok {
		return nil, fmt.Errorf("no counters for metric %q", key)
	}
	values := make([]float64, len(cols))
	dest := make([]any, len(cols))
	for i := range values {
		dest[i] = &values[i]
	}
	if err := pool.QueryRow(ctx, query, args...).Scan(dest...); err != nil {
		return nil, fmt.Errorf("read %s counters: %w", key, err)
	}
	out := make(map[string]float64, len(cols))
	for i, col := range cols {
		out[col] = values[i]
	}
	return out, nil
}

// captureOutcomeBaseline records the metric's counters at apply time, at:
// the database clock the monitor judges the window by (executor-31).
func captureOutcomeBaseline(
	ctx context.Context, pool *pgxpool.Pool, metric, table string, at time.Time,
) (*outcomeBaseline, error) {
	counters, err := readOutcomeCounters(ctx, pool, metric, table)
	if err != nil {
		return nil, err
	}
	return &outcomeBaseline{Metric: metric, Table: table, At: at.UTC(),
		Counters: counters}, nil
}

// judgeOutcome decides the metric's verdict over the window.
func judgeOutcome(b outcomeBaseline, now map[string]float64, at time.Time) metricJudgement {
	var j metricJudgement
	switch b.Metric {
	case metricRoleSpills:
		j = judgeRoleSpills(b, now, at.Sub(b.At))
	case metricTempSpills:
		j = judgeTempSpills(b.Counters, now, at.Sub(b.At))
	case metricDeadTuples:
		j = judgeDeadTuples(b.Counters, now)
	case metricHotUpdates:
		j = judgeHotUpdates(b.Counters, now)
	case metricRequestedCheckpoints:
		j = judgeRequestedCheckpoints(b.Counters, now)
	default:
		j = metricJudgement{Verdict: verify.OutcomeUnverifiable, Terminal: true,
			Reason: fmt.Sprintf("no targeted metric %q to verify the change", b.Metric)}
	}
	j.Metric = b.Metric
	return j
}

// configPrediction is the rule-based prediction of a config change with a
// targeted metric (the bars its judge credits).
func configPrediction(metric string) verify.Prediction {
	switch metric {
	case metricRoleSpills:
		return ruleBasedPrediction("", metric, -50, "temporary bytes per call fall by half")
	case metricTempSpills:
		return ruleBasedPrediction("", metric, -50,
			"temp files at most half of what the pre-change rate predicts")
	case metricDeadTuples:
		return ruleBasedPrediction("", metric, -20,
			"the dead-tuple ratio falls by a fifth once autovacuum runs")
	case metricHotUpdates:
		return ruleBasedPrediction("", metric, 5,
			"the share of HOT updates rises by 5 points")
	case metricRequestedCheckpoints:
		return ruleBasedPrediction("", metric, -50,
			"the requested share of checkpoints halves or falls under 20%")
	}
	return verify.NoPrediction("", "no targeted metric to verify this change")
}

func counters(m map[string]float64, keys ...string) ([]float64, bool) {
	out := make([]float64, len(keys))
	for i, k := range keys {
		v, ok := m[k]
		if !ok {
			return nil, false
		}
		out[i] = v
	}
	return out, true
}

func insufficient(reason string, terminal bool) metricJudgement {
	return metricJudgement{Verdict: verify.OutcomeInsufficient, Reason: reason,
		Terminal: terminal}
}

// judgeTempSpills compares the temp files observed in the window with
// those the pre-change rate predicts: at most half is improved, at least
// double is a regression, anything between is neutral.
func judgeTempSpills(before, after map[string]float64, elapsed time.Duration) metricJudgement {
	b, ok1 := counters(before, "temp_files", "rate_per_sec")
	a, ok2 := counters(after, "temp_files")
	if !ok1 || !ok2 {
		return metricJudgement{Verdict: verify.OutcomeUnverifiable, Terminal: true,
			Reason: "temp-file counters missing; not credited"}
	}
	if b[0] <= 0 || b[1] <= 0 {
		return insufficient("no temp-file spills before the change; nothing to improve", true)
	}
	if a[0] < b[0] {
		return insufficient("statistics were reset during the window; not credited", true)
	}
	expected := b[1] * elapsed.Seconds()
	if expected < minExpectedSpills-judgeEpsilon {
		return insufficient(fmt.Sprintf("too few spills expected in the window (%.1f) to "+
			"judge", expected), false)
	}
	observed := a[0] - b[0]
	change := (observed/expected - 1) * 100
	j := metricJudgement{ObservedPct: &change, Before: expected, After: observed}
	switch {
	case observed <= spillDropFactor*expected+judgeEpsilon:
		j.Verdict = verify.OutcomeImproved
		j.Reason = fmt.Sprintf("temp files fell: %.0f observed vs %.1f expected", observed,
			expected)
	case observed >= spillRiseFactor*expected-judgeEpsilon:
		j.Verdict = verify.OutcomeRegressed
		j.Reason = fmt.Sprintf("temp files rose: %.0f observed vs %.1f expected", observed,
			expected)
	default:
		j.Verdict = verify.OutcomeNeutral
		j.Reason = fmt.Sprintf("temp files did not fall: %.0f observed vs %.1f expected",
			observed, expected)
	}
	return j
}

// judgeDeadTuples credits an autovacuum change when autovacuum ran and
// the dead-tuple ratio fell by at least 20%.
func judgeDeadTuples(before, after map[string]float64) metricJudgement {
	b, ok1 := counters(before, "n_dead_tup", "n_live_tup", "autovacuum_count")
	a, ok2 := counters(after, "n_dead_tup", "n_live_tup", "autovacuum_count")
	if !ok1 || !ok2 {
		return metricJudgement{Verdict: verify.OutcomeUnverifiable, Terminal: true,
			Reason: "dead-tuple counters missing; not credited"}
	}
	if b[0] <= 0 || b[0]+b[1] <= 0 {
		return insufficient("no dead tuples before the change; nothing to improve", true)
	}
	if a[2] <= b[2] {
		return insufficient("autovacuum did not run on the target during the window", false)
	}
	r0 := b[0] / (b[0] + b[1])
	r1 := 0.0
	if a[0]+a[1] > 0 {
		r1 = a[0] / (a[0] + a[1])
	}
	change := (r1/r0 - 1) * 100
	j := metricJudgement{ObservedPct: &change, Before: r0, After: r1}
	if r1 <= deadRatioFactor*r0+judgeEpsilon {
		j.Verdict = verify.OutcomeImproved
		j.Reason = fmt.Sprintf("dead-tuple ratio fell from %.3f to %.3f", r0, r1)
		return j
	}
	j.Verdict = verify.OutcomeNeutral
	j.Reason = fmt.Sprintf("dead-tuple ratio did not fall enough (%.3f -> %.3f)", r0, r1)
	return j
}

// judgeHotUpdates credits a fillfactor change when the window's share of
// HOT updates beats the lifetime share by 5 points.
func judgeHotUpdates(before, after map[string]float64) metricJudgement {
	b, ok1 := counters(before, "n_tup_upd", "n_tup_hot_upd")
	a, ok2 := counters(after, "n_tup_upd", "n_tup_hot_upd")
	if !ok1 || !ok2 {
		return metricJudgement{Verdict: verify.OutcomeUnverifiable, Terminal: true,
			Reason: "update counters missing; not credited"}
	}
	updates := a[0] - b[0]
	if updates < minWindowUpdates {
		return insufficient(fmt.Sprintf("too few updates in the window (%.0f) to judge",
			updates), false)
	}
	base := 0.0
	if b[0] > 0 {
		base = b[1] / b[0]
	}
	window := (a[1] - b[1]) / updates
	change := (window - base) * 100
	j := metricJudgement{ObservedPct: &change, Before: base, After: window}
	if window-base >= hotRatioGain-judgeEpsilon {
		j.Verdict = verify.OutcomeImproved
		j.Reason = fmt.Sprintf("HOT update share rose from %.3f to %.3f", base, window)
		return j
	}
	j.Verdict = verify.OutcomeNeutral
	j.Reason = fmt.Sprintf("HOT update share did not rise enough (%.3f -> %.3f)", base,
		math.Max(window, 0))
	return j
}
