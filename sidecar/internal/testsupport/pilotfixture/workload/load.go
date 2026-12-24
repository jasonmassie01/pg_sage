//go:build integration

// Package workload replays measured PostgreSQL regressions in isolated databases.
package workload

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/analyzer"
	cp "github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/optimizer"
	"github.com/pg-sage/sidecar/internal/planhash"
	"github.com/pg-sage/sidecar/internal/querystore"
	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/snapstore"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
	"github.com/pg-sage/sidecar/internal/verify"
)

// ApproveAndMeasure replays live counters on a compressed clock, with
// a caller-provided human decision. No action verdict is supplied.
func (f *Fixture) ApproveAndMeasure(t *testing.T, view *coordinator.View, link *bridge.Link,
	approve func(cp.Plan)) {
	t.Helper()
	if approve == nil || view == nil || view.Discovery.Pilot == nil || link == nil ||
		link.Status != "proposed" || link.Revision != view.Discovery.Pilot.Revision ||
		link.ActionID != nil || link.QueueID != nil || link.PlanHash == link.Revision {
		t.Fatalf("expected an unexecuted proposal for this discovery: %+v", link)
	}
	f.id = view.RunID
	beforePlan := f.explain(t)
	if beforePlan.Node != "Seq Scan" || beforePlan.blocks() == 0 {
		t.Fatalf("want a measured sequential baseline: %+v", beforePlan)
	}
	before := f.batches(t, 31)
	var anchor time.Time
	if err := f.Pool.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&anchor); err != nil {
		t.Fatal(err)
	}
	f.monitorSamples(t, anchor.Add(-31*time.Minute), before)
	run, tick := f.approve(t, link, approve)
	f.checkCollector(t, f.sample(t))
	after := f.batches(t, 30)
	afterPlan := f.explain(t)
	if afterPlan.Index != "pilot_ops_region" || afterPlan.Hash == beforePlan.Hash ||
		afterPlan.blocks() == 0 || afterPlan.blocks()*10 >= beforePlan.blocks() {
		t.Fatalf("plan did not reduce buffer accesses: before=%+v after=%+v", beforePlan, afterPlan)
	}
	t.Logf("CHECK-03 plan and buffers before %+v after %+v", beforePlan, afterPlan)
	f.settle(t, run, tick, before, after)
	f.checkReleased(t)
}

const measuredRead = "SELECT id FROM public.pilot_ops WHERE region = $1"

type Fixture struct {
	*coordinator.Coordinator
	id           int64
	version      int
	readCounters string
	writer       *snapstore.Writer
	now          time.Time
}

type liveSample struct {
	collector.QueryStats
	epoch time.Time
}

// New creates a disposable database with real measured growth, two hourly
// rollups and the matching finding inputs. The caller starts the review.
func New(t *testing.T) *Fixture {
	t.Helper()
	return newMeasuredFixture(t, 0)
}

func newMeasuredFixture(t *testing.T, lag time.Duration) *Fixture {
	t.Helper()
	ctx := t.Context()
	pc, err := pgxpool.ParseConfig(testdb.CreateDatabase(t, "pilot_measured"))
	if err != nil {
		t.Fatal(err)
	}
	pc.ConnConfig.RuntimeParams["max_parallel_workers_per_gather"] = "0"
	pc.ConnConfig.RuntimeParams["jit"] = "off"
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err = schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err = schema.MigrateConfigSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Review.Enabled = true
	cfg.Review.DeepReview.Enabled = true
	cfg.Review.DeepReview.ProposalsEnabled = false
	cfg.Trust.Level = "advisory"
	cfg.Verify.WindowMinutes = 60
	cfg.Safety.DDLTimeoutSeconds = 60
	f := &Fixture{Coordinator: &coordinator.Coordinator{
		Pool: pool, Config: cfg, Owner: "leader", Platform: "postgres"},
		writer: snapstore.NewWriter()}
	// The inserts cross the autovacuum threshold. A concurrent maintenance lock
	// must block preflight, so isolate this measured case and ANALYZE explicitly.
	// TestPilotExplainsMaintenanceLock checks refusal under a real conflicting lock.
	f.exec(t, `CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
  CREATE TABLE public.pilot_ops(region text,id integer) WITH (autovacuum_enabled=false);
  INSERT INTO public.pilot_ops SELECT CASE WHEN i=1 THEN 'rare' ELSE 'main' END,i
    FROM generate_series(1,500) i;
  ANALYZE public.pilot_ops`)
	err = pool.QueryRow(ctx, `SELECT current_database(),current_setting('server_version_num')::int`).
		Scan(&f.Database, &f.version)
	if err != nil {
		t.Fatal(err)
	}
	f.Version = strconv.Itoa(f.version / 10000)
	f.readCounters = f.scopedCounters(t)
	f.regress(t, lag)
	return f
}

func (f *Fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *Fixture) reads(t *testing.T, n int) {
	t.Helper()
	for range n {
		var id int
		err := f.Pool.QueryRow(t.Context(), measuredRead, pgx.QueryExecModeExec, "rare").Scan(&id)
		if err != nil || id != 1 {
			t.Fatalf("unexpected result %d, %v", id, err)
		}
	}
}

// The read and the paired cumulative sample must be sequential. The action
// must not overlap either measured window.
func (f *Fixture) batches(t *testing.T, n int) []liveSample {
	t.Helper()
	out := make([]liveSample, n)
	prev := f.sample(t)
	for i := range out {
		f.reads(t, 4)
		v := f.sample(t)
		if v.Calls != prev.Calls+4 || !v.epoch.Equal(prev.epoch) || v.QueryID != prev.QueryID ||
			v.TotalExecTime <= prev.TotalExecTime {
			t.Fatalf("lost interval %d: %+v after %+v", i, v, prev)
		}
		out[i], prev = v, v
	}
	return out
}

func (f *Fixture) persist(t *testing.T, at time.Time, s liveSample) {
	t.Helper()
	data, err := json.Marshal([]collector.QueryStats{s.QueryStats})
	if err != nil {
		t.Fatal(err)
	}
	system, err := json.Marshal(map[string]time.Time{"statements_epoch": s.epoch})
	if err != nil {
		t.Fatal(err)
	}
	err = f.writer.Persist(t.Context(), f.Pool, at, []snapstore.Row{
		{Category: "queries", Data: data}, {Category: "system", Data: system},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *Fixture) regress(t *testing.T, lag time.Duration) {
	t.Helper()
	hour, err := rollupHour(t.Context())
	if err != nil {
		t.Fatalf("wait for a stable UTC hour: %v", err)
	}
	first := hour.Add(-2*time.Hour - lag)
	f.reads(t, 4)
	anchor := f.sample(t)
	f.persist(t, first.Add(-time.Minute), anchor)
	var elapsed [2]float64
	for i := range elapsed {
		if i == 1 {
			f.exec(t, `INSERT INTO public.pilot_ops SELECT 'main',i
    FROM generate_series(501,120000) i; ANALYZE public.pilot_ops`)
		}
		start := first.Add(time.Duration(i) * time.Hour)
		for j, s := range f.batches(t, 5) {
			f.persist(t, start.Add(time.Duration(j+1)*time.Minute), s)
		}
		report, err := querystore.RollupHour(t.Context(), f.Pool, start)
		if err != nil || report.EpochBreaks != 0 || report.Queryids != 1 ||
			report.EpochSource != "recorded" || report.SampledExecMs <= 0 {
			t.Fatalf("rollup %+v %v", report, err)
		}
		elapsed[i] = report.SampledExecMs
	}
	if elapsed[1] <= 2*elapsed[0] {
		t.Fatalf("no observed growth regression: %v", elapsed)
	}
	f.findings(t, anchor.QueryID)
	t.Logf("CHECK-01 query %d grew from %.4f to %.4f ms/call over 20 reads each",
		anchor.QueryID, elapsed[0]/20, elapsed[1]/20)
}

// Feed the typed optimizer recommendation to the same finding path as the
// seeded acceptance test, binding the server's actual query ID.
func (f *Fixture) findings(t *testing.T, id int64) {
	t.Helper()
	f.exec(t, `INSERT INTO sage.findings(category,severity,object_type,object_identifier,
  title,detail) VALUES ('query_regression','warning','query',$1,'Measured growth',
  jsonb_build_object('queryid',$2::bigint))`, "queryid:"+strconv.FormatInt(id, 10), id)
	rec := analyzer.OptimizerRecommendationFinding(optimizer.Recommendation{
		Table: "public.pilot_ops", DDL: seed.DDL, DropDDL: seed.DropDDL,
		Severity: "warning", AffectedQueryIDs: []int64{id}})
	f.exec(t, `INSERT INTO sage.findings(category,severity,object_type,object_identifier,
  title,detail,recommended_sql,rollback_sql) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`,
		rec.Category, rec.Severity, rec.ObjectType, rec.ObjectIdentifier,
		rec.Title, rec.Detail, rec.RecommendedSQL, rec.RollbackSQL)
}

// Decision verifies that discovery selected the exact query observed by PostgreSQL.
func (f *Fixture) Decision(t *testing.T) *coordinator.View {
	t.Helper()
	ctx := t.Context()
	view, err := coordinator.Latest(ctx, f.Pool, f.Database)
	if err != nil || view == nil || view.State != "concluded" || view.Discovery.Pilot == nil ||
		view.Discovery.Pilot.Proposal == nil || view.Discovery.Pilot.Proposal.SQL != seed.DDL ||
		view.Discovery.Calls != 20 || view.Discovery.PriorCalls != 20 ||
		view.Discovery.QueryID != strconv.FormatInt(f.sample(t).QueryID, 10) {
		t.Fatalf("review did not identify the measured regression: %+v %v", view, err)
	}
	return view
}

// AssertIdle checks the queue, effect ledger, authority and physical catalog.
func (f *Fixture) AssertIdle(t *testing.T) {
	t.Helper()
	var idle bool
	err := f.Pool.QueryRow(t.Context(), `SELECT to_regclass('public.pilot_ops_region') IS NULL
  AND NOT EXISTS(SELECT FROM sage.action_queue) AND NOT EXISTS(SELECT FROM sage.action_log)
  AND NOT EXISTS(SELECT FROM sage.execution_attempt)
  AND NOT EXISTS(SELECT FROM sage.plan_approval WHERE voided_at IS NULL)`).
		Scan(&idle)
	if err != nil || !idle {
		t.Fatalf("unapproved change: %v %v", idle, err)
	}
}

func (f *Fixture) approve(t *testing.T, l *bridge.Link, approve func(cp.Plan)) (cp.Step, func()) {
	t.Helper()
	ctx := t.Context()
	f.now = time.Now()
	e := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &f.now)
	tick := func() {
		if err := e.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tick()
	store := cp.NewStore(f.Pool).WithReviewPilot(true)
	p, err := store.Get(ctx, l.PlanID)
	if err != nil || p.Status != cp.StatusProposed || p.Origin != cp.OriginGenerator ||
		p.PlanHash != l.PlanHash || len(p.Steps) != 1 {
		t.Fatalf("invalid pending decision: %+v %v", p, err)
	}
	f.AssertIdle(t)
	approve(p)
	tick()
	p, err = store.Get(ctx, l.PlanID)
	if err != nil || len(p.Steps) != 1 || p.Steps[0].Runtime.State != cp.StateExecuted ||
		p.Steps[0].Runtime.ActionLogID == nil || p.Steps[0].Runtime.ExecutedAt == nil {
		t.Fatalf("missing action: %+v %v", p, err)
	}
	run := p.Steps[0]
	var actor int
	err = f.Pool.QueryRow(ctx, `SELECT q.decided_by FROM sage.action_log a
  JOIN sage.action_queue q ON q.action_log_id=a.id AND q.finding_id=a.finding_id
  JOIN sage.plan_approval h ON h.plan_id=$3 AND h.plan_hash=$4 AND h.voided_at IS NULL
  WHERE a.id=$1 AND a.sql_executed=$2 AND q.status='executed'
  AND q.decided_by=h.approver_user_id AND a.approved_by=h.approver_user_id`,
		*run.Runtime.ActionLogID, seed.DDL, l.PlanID, l.PlanHash).Scan(&actor)
	if err != nil || actor <= 0 {
		t.Fatalf("missing approved concurrent build: %d %v", actor, err)
	}
	t.Logf("CHECK-02 review %d plan %d approved by user %d action %d",
		f.id, l.PlanID, actor, *run.Runtime.ActionLogID)
	return run, tick
}

type measuredPlan struct {
	Node  string  `json:"Node Type"`
	Index string  `json:"Index Name"`
	Rows  float64 `json:"Actual Rows"`
	Hits  int64   `json:"Shared Hit Blocks"`
	Reads int64   `json:"Shared Read Blocks"`
	Hash  string  `json:"-"`
}

func (p measuredPlan) blocks() int64 { return p.Hits + p.Reads }

func (f *Fixture) explain(t *testing.T) measuredPlan {
	t.Helper()
	var raw []byte
	err := f.Pool.QueryRow(t.Context(),
		"EXPLAIN (ANALYZE, BUFFERS, TIMING OFF, FORMAT JSON) "+measuredRead,
		pgx.QueryExecModeExec, "rare").Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	var result []struct{ Plan measuredPlan }
	err = json.Unmarshal(raw, &result)
	if err != nil || len(result) != 1 || result[0].Plan.Rows != 1 {
		t.Fatalf("invalid one-row EXPLAIN result: %+v %v", result, err)
	}
	p := result[0].Plan
	p.Hash, err = planhash.Compute(raw)
	if err != nil || p.Hash == "" {
		t.Fatalf("plan hash %+v %v", p, err)
	}
	return p
}

func (f *Fixture) measure(t *testing.T, id int64, from time.Time) verify.Measurement {
	t.Helper()
	read := verify.NewCounterSource(f.Pool)
	window, err := read.Window(t.Context(), []int64{id}, from, from.Add(30*time.Minute), time.Minute)
	if err != nil || window.EpochBreak || len(window.Series[id]) != 30 {
		t.Fatalf("bucket count=%d break=%v %v", len(window.Series[id]), window.EpochBreak, err)
	}
	var intervals []verify.Interval
	for _, b := range window.Series[id] {
		if b.Calls != 4 || b.Rows != 4 || b.Blocks <= 0 {
			t.Fatalf("wrong sample: %+v", b)
		}
		intervals = append(intervals, verify.Interval{Calls: b.Calls, TotalMs: b.TotalMs})
	}
	return verify.Summarize(intervals)
}

func (f *Fixture) settle(t *testing.T, run cp.Step, tick func(),
	before, after []liveSample) {
	t.Helper()
	ctx := t.Context()
	cut := *run.Runtime.ExecutedAt
	for i, s := range append(before, after...) {
		f.persist(t, cut.Add(time.Duration(i-len(before))*time.Minute+45*time.Second), s)
	}
	f.now = cut.Add(35 * time.Minute)
	tick()
	id := before[0].QueryID
	left, right := f.measure(t, id, cut.Add(-30*time.Minute)), f.measure(t, id, cut)
	result := verify.Compare(left, right, verify.Thresholds{})
	if result.Verdict != verify.OutcomeImproved || result.After.Samples != 120 ||
		result.Before.Samples != 120 {
		t.Fatalf("no measured improvement: %+v", result)
	}
	actionID := *run.Runtime.ActionLogID
	f.monitorSamples(t, cut.Add(45*time.Second), after)
	f.checkMonitor(t, actionID, id)
	tick()
	tick()
	got, err := bridge.Lookup(ctx, f.Pool, f.Database, f.id)
	if err != nil || got == nil || got.ActionID == nil || *got.ActionID != actionID ||
		got.Status != "completed" || got.Verdict != result.Verdict {
		t.Fatalf("scoped outcome %+v, %v", got, err)
	}
	f.assertReceipt(t, got, id)
	t.Logf("CHECK-04 verifier %s before %s after %s, 120 calls per side across 30 buckets",
		result.Verdict, left.AverageLatency, right.AverageLatency)
}

func (f *Fixture) assertReceipt(t *testing.T, l *bridge.Link, id int64) {
	t.Helper()
	type window struct {
		Samples int     `json:"samples"`
		Blocks  float64 `json:"blocks_per_call"`
	}
	var receipt struct {
		Targets map[string]struct {
			Before, After window
			Change        float64 `json:"change_pct"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(l.Measurement, &receipt); err != nil {
		t.Fatal(err)
	}
	got, ok := receipt.Targets[strconv.FormatInt(id, 10)]
	if !ok || got.Before.Samples != 30 || got.After.Samples != 30 ||
		got.After.Blocks <= 0 || got.Before.Blocks <= got.After.Blocks*10 || got.Change >= 0 {
		t.Fatalf("unexpected measured plan outcome: %s", l.Measurement)
	}
	t.Logf("CHECK-05 persisted blocks/call %.2f to %.2f, mean change %+.2f%%",
		got.Before.Blocks, got.After.Blocks, got.Change)
}

// Run one normal collection before the post-change reads. It observes the
// anchor with zero new calls. The monitor must keep this target in the sample.
func (f *Fixture) checkCollector(t *testing.T, want liveSample) {
	t.Helper()
	var prev int64
	err := f.Pool.QueryRow(t.Context(), "SELECT coalesce(max(id),0) FROM sage.query_store").
		Scan(&prev)
	if err != nil {
		t.Fatal(err)
	}
	c := collector.New(f.Pool, f.Config, f.version, func(string, string, ...any) {})
	source := verify.NewPostgresStateStore(f.Pool, 1)
	c.WithPinSource(collector.PinSourceFunc(source.OpenTargetIDs))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	stopped := make(chan struct{})
	go func() { defer close(stopped); c.Run(ctx) }()
	defer func() { cancel(); <-stopped }()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatalf("collector did not persist target: %+v", c.Status())
		case <-ticker.C:
			var recorded bool
			err := f.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM sage.query_store
    WHERE queryid=$1 AND calls=$2 AND stats_epoch=$3 AND id>$4)`, want.QueryID, want.Calls,
				want.epoch, prev).
				Scan(&recorded)
			if err != nil {
				t.Fatal(err)
			}
			if !recorded {
				continue
			}
			checkPinnedSnapshot(t, c.LatestSnapshot(), want)
			return
		}
	}
}

func checkPinnedSnapshot(t *testing.T, s *collector.Snapshot, want liveSample) {
	t.Helper()
	if s == nil {
		t.Fatal("collector persisted without a snapshot")
	}
	for _, q := range s.Queries {
		if q.QueryID == want.QueryID && q.Calls == want.Calls &&
			q.TotalExecTime == want.TotalExecTime && q.SharedBlksHit == want.SharedBlksHit &&
			q.SharedBlksRead == want.SharedBlksRead && q.WALBytes == want.WALBytes &&
			slices.Contains(q.AdmittedBy, "pinned") {
			t.Logf("CHECK-06 collector matched %d calls and %d shared buffers", q.Calls,
				q.SharedBlksHit+q.SharedBlksRead)
			return
		}
	}
	t.Fatalf("collector disagrees with counters for query %d", want.QueryID)
}
