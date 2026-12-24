// Package pilotfixture exercises the advisory pilot and independent human approval
// in disposable PostgreSQL integration tests. Production code must not import it.
package pilotfixture

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	cp "github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/outcomes"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/snapstore"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
	"github.com/pg-sage/sidecar/internal/verify"
)

// Seed prepares a matching candidate and two complete hourly rollups.
// It deliberately leaves the review, plan and approval tables untouched.
func Seed(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seed.Regression(t, pool)
}

type fixture struct {
	Pool     *pgxpool.Pool
	Config   *config.Config
	Database string
}

// ApproveAndMeasure checks that the receipt is advisory, proposes one independent
// operator-authored plan and requires the caller to approve its current hash.
// It runs an isolated plan worker and returns the completed, measured plan ID.
func ApproveAndMeasure(t *testing.T, pool *pgxpool.Pool, cfg *config.Config, database string,
	view *coordinator.View, approve func(cp.Plan)) int64 {
	t.Helper()
	if approve == nil || pool == nil || cfg == nil || database == "" {
		t.Fatal("missing pilot fixture input or approval callback")
	}
	if view == nil || view.RunID <= 0 || view.State != "concluded" ||
		view.Pack == "" || view.Discovery.Ratio != 2.5 || view.Discovery.Pilot == nil ||
		view.Discovery.Pilot.Proposal == nil || view.Discovery.Pilot.Database != database {
		t.Fatalf("missing scoped pilot decision: %+v", view)
	}
	c := &fixture{Pool: pool, Config: cfg, Database: database}
	ctx := context.Background()
	assertReadOnlyDecision(t, c, view)
	store := cp.NewStore(c.Pool)
	p := operatorPlan(t, c, store, view)
	now := time.Now()
	engine := Engine(t, c.Pool, c.Config, c.Database, &now)
	tick := func() {
		if err := engine.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tick()
	absentBeforeApproval(t, c, store, p, view.Discovery.Pilot.Revision)
	approve(p)
	tick()
	started, err := store.Get(ctx, p.ID)
	if err != nil || len(started.Steps) != 1 ||
		started.Steps[0].Runtime.State != cp.StateExecuted ||
		started.Steps[0].Runtime.ExecutedAt == nil || started.Steps[0].Runtime.ActionLogID == nil {
		t.Fatalf("execution %+v %v", started, err)
	}
	rt := started.Steps[0].Runtime
	Measurements(t, c.Pool, *rt.ExecutedAt)
	now = rt.ExecutedAt.Add(35 * time.Minute)
	tick()
	err = verify.NewOutcomeStore(c.Pool).RecordVerdict(ctx, verify.Outcome{
		ActionLogID: *rt.ActionLogID, Verdict: verify.OutcomeImproved, Reason: "generic fixture"})
	if err != nil {
		t.Fatal(err)
	}
	tick()
	tick()
	checkPilotResult(t, c, store, p, *rt.ActionLogID)
	return p.ID
}

func operatorPlan(t *testing.T, c *fixture, s *cp.Store, v *coordinator.View) cp.Plan {
	t.Helper()
	a := v.Discovery.Pilot.Proposal
	finding, err := strconv.ParseInt(a.FindingID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	q, err := strconv.ParseInt(v.Discovery.Pilot.QueryID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	p := cp.Plan{
		Goal:   "Reduce duration for " + v.Discovery.QueryID + " in review " + v.Discovery.Pilot.Revision,
		Origin: cp.OriginPerson, OriginRef: "user:7", CreatedBy: "operator", Status: cp.StatusProposed,
		PackHash: v.Pack, Scope: cp.Scope{Objects: []string{a.Target}, QueryIDs: []int64{q}},
		Steps: []cp.Step{{Ordinal: 1, Kind: cp.KindAction, ActionType: "create_index_concurrently",
			ProposedSQL: a.SQL, RollbackSQL: a.RollbackSQL, FindingID: &finding,
			EvidenceIDs: []string{"schema/table/" + a.Target}, TargetQueryIDs: []int64{q},
			Metric: cp.MetricTimePerCall, ExpectedDirection: cp.DirectionDown, ExpectedSource: cp.SourceNone,
			Guardrails:  []cp.Guardrail{{Metric: cp.MetricBlocksPerCall, MaxRegressPct: 10}},
			MinEvidence: cp.MinEvidence{MinCalls: 30, MinSamples: 30}, DeadlineMinutes: 60,
			OnUnverifiable: cp.ActionHaltAsk}},
	}
	saved, err := s.Create(context.Background(), p, cp.NewDBResolver(c.Pool, c.Pool))
	if err != nil || saved.Status != cp.StatusProposed {
		t.Fatalf("create plan: %+v %v", saved, err)
	}
	return saved
}

// Engine uses the real executor and an explicit test maintenance window.
func Engine(t *testing.T, pool *pgxpool.Pool, cfg *config.Config, database string,
	now *time.Time) *cp.Engine {
	c := &fixture{Pool: pool, Config: cfg, Database: database}
	t.Helper()
	ex := executor.New(c.Pool, c.Config, time.Time{}, func(string, string, ...any) {})
	doc := policy.UnattendedProfile()
	doc.MaintenanceWindows = []string{"always"}
	ex.EnableStandingPolicyDocument(doc, nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := ex.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	engine, err := cp.NewEngine(cp.EngineConfig{Pool: c.Pool, Executor: ex, Owner: "operator-engine",
		Database: c.Database, Verdicts: cp.NewDBVerdicts(c.Pool), Waits: ex.VerificationWaits(),
		ReviewPilotEnabled: cfg.Review.DeepReview.ProposalsEnabled,
		ReviewAuthority:    cp.ReviewAuthority{Control: c.Pool},
		Now:                func() time.Time { return *now }})
	if err != nil {
		t.Fatal(err)
	}
	if err = ex.AddApprovedActionRunner("plans", []string{executor.PlanStepIdentityPrefix},
		engine.Runner(ex)); err != nil {
		t.Fatal(err)
	}
	return engine
}

func absentBeforeApproval(t *testing.T, c *fixture, s *cp.Store, p cp.Plan, revision string) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Approve(ctx, p.ID, revision, 7); !errors.Is(err, cp.ErrStaleHash) {
		t.Fatalf("pilot receipt treated as approval: %v", err)
	}
	var absent bool
	err := c.Pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM sage.action_queue)
  AND to_regclass('public.pilot_ops_region') IS NULL`).Scan(&absent)
	if err != nil || !absent {
		t.Fatalf("early operation: %t %v", absent, err)
	}
}

// Measurements feeds cumulative collector counters. The watch reads actual Postgres
// snapshot intervals, independently of the injected generic verdict.
func Measurements(t *testing.T, pool *pgxpool.Pool, cut time.Time) {
	t.Helper()
	writer := snapstore.NewWriter()
	epoch, err := json.Marshal(map[string]any{"active_backends": 1,
		"statements_epoch": cut.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	var ms int
	for i := -32; i <= 31; i++ {
		at := cut.Add(time.Duration(i)*time.Minute + 10*time.Second)
		calls := (i + 33) * 10
		ms += 25
		if i >= 0 {
			ms -= 15
		}
		data, err := json.Marshal([]map[string]any{{"queryid": int64(-9223372036854775807),
			"query": "SELECT fixture", "calls": calls, "rows": calls, "total_exec_time": ms,
			"shared_blks_hit": calls, "shared_blks_read": 0, "temp_blks_written": 0, "temp_blks_read": 0}})
		if err != nil {
			t.Fatal(err)
		}
		if err = writer.Persist(context.Background(), pool, at, []snapstore.Row{
			{Category: "queries", Data: data}, {Category: "system", Data: epoch},
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func checkPilotResult(t *testing.T, c *fixture, s *cp.Store, p cp.Plan, id int64) {
	t.Helper()
	ctx := context.Background()
	finished, err := s.Get(ctx, p.ID)
	if err != nil || finished.Status != cp.StatusCompleted ||
		finished.Steps[0].Runtime.Verdict != cp.OutcomeImproved {
		t.Fatalf("plan result %+v %v", finished, err)
	}
	ledger, err := outcomes.Read(ctx, c.Pool, c.Database, outcomes.Query{PlanID: p.ID})
	if err != nil || len(ledger.Rows) != 1 || ledger.Rows[0].ActionID != id ||
		ledger.Rows[0].Verdict != outcomes.VerdictImproved {
		t.Fatalf("scoped outcomes %+v %v", ledger, err)
	}
	var match bool
	err = c.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM sage.action_log a
  JOIN sage.action_queue q ON q.action_log_id=a.id AND q.finding_id=a.finding_id
  JOIN sage.plan_step s ON s.action_log_id=a.id AND s.finding_id=a.finding_id
  JOIN sage.plan_event e ON e.step_id=s.id AND e.plan_hash=$1
  WHERE a.id=$2 AND a.sql_executed=$3 AND q.status='executed'
  AND e.detail #>> '{measurement,targets,-9223372036854775807,metric}'='time_per_call'
  AND (e.detail #>> '{measurement,targets,-9223372036854775807,change_pct}')::float8 < -50
  AND to_regclass('public.pilot_ops_region') IS NOT NULL)`, p.PlanHash, id, seed.DDL).Scan(&match)
	if err != nil || !match {
		t.Fatalf("missing linked operation or measurements %t %v", match, err)
	}
}

func assertReadOnlyDecision(t *testing.T, c *fixture, v *coordinator.View) {
	t.Helper()
	ctx := context.Background()
	p := v.Discovery.Pilot
	if p.RunID != v.RunID || !p.AdvisoryOnly || p.Status != "proposed" || len(p.Revision) != 64 ||
		p.QueryID != v.Discovery.QueryID || p.QueryID != "-9223372036854775807" ||
		p.Proposal.SQL != seed.DDL || p.Proposal.RollbackSQL != seed.DropDDL {
		t.Fatalf("unexpected discovery receipt: %+v", p)
	}
	if p.Proposal.TableOID == 0 || len(p.Proposal.KeyAttributes) != 1 ||
		p.Proposal.KeyAttributes[0].Name != "region" {
		t.Fatalf("missing stored target: %+v", p.Proposal)
	}
	if other, err := coordinator.Latest(ctx, c.Pool, c.Database+"_other"); err != nil || other != nil {
		t.Fatalf("decision leaked: %+v %v", other, err)
	}
	var idle bool
	err := c.Pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM sage.action_queue)
  AND NOT EXISTS(SELECT FROM sage.plan) AND to_regclass('public.pilot_ops_region') IS NULL`).
		Scan(&idle)
	if err != nil || !idle {
		t.Fatalf("review issued changes: %t %v", idle, err)
	}
}
