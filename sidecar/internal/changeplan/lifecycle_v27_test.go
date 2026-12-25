package changeplan

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/verify"
)

func TestCancelIssuedInstructionReleasesNextPlan(t *testing.T) {
	f := newEngineFixture(t, "plan_cancel_issued")
	p := f.approved(operatorPlan())
	f.tick()
	if f.step1(p.ID).State != StateAwaitingOperator {
		t.Fatal("operator was never asked")
	}
	if err := f.store.Cancel(f.ctx, p.ID, "withdraw instruction", 7); err != nil {
		t.Fatal(err)
	}
	rt := f.step1(p.ID)
	if rt.State != StateSkipped || !strings.Contains(rt.StateReason, "reconcile") {
		t.Errorf("issued instruction not withdrawn: %+v", rt)
	}
	next := f.approved(chain(1, 101))
	f.tick()
	if rt := f.step1(next.ID); rt.State != StateExecuted || f.manual.callCount() != 1 {
		t.Fatalf("cancelled operator still blocks actions: %+v", rt)
	}
}

func TestLiveCheckRecordsReadAndBlocksMismatch(t *testing.T) {
	f := newEngineFixture(t, "plan_check_live")
	var value string
	err := f.pool.QueryRow(f.ctx, "SELECT current_setting('random_page_cost')").Scan(&value)
	if err != nil || value == "" {
		t.Fatalf("setting: %q %v", value, err)
	}
	p := chain(2, 101)
	p.Steps[0] = checkStep(1, "")
	p.Steps[0].Landing = &Landing{Setting: "random_page_cost", Value: "12345.67"}
	hash := PlanHash(p)
	bad := f.approved(p)
	f.tick()
	f.tick()
	if got := f.get(bad.ID); got.Status != StatusHalted || got.Steps[0].Runtime.State != StateFailed ||
		f.manual.callCount() != 0 {
		t.Fatalf("false check did not block: %+v", got)
	}
	if err := f.store.Resume(f.ctx, bad.ID, bad.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if got := f.get(bad.ID); got.Steps[1].Runtime.State != StateSkipped || f.manual.callCount() != 0 {
		t.Fatal("resume fabricated a passing check")
	}
	p.Steps[0].Landing.Value = value
	if hash == PlanHash(p) {
		t.Fatal("check predicate not hashed")
	}
	good := f.approved(p)
	f.tick()
	if rt := f.step1(good.ID); rt.State != StateKept ||
		!strings.Contains(rt.StateReason, "random_page_cost") {
		t.Fatalf("missing check evidence: %+v", rt)
	}
	var saved bool
	err = f.pool.QueryRow(f.ctx, `SELECT EXISTS(SELECT FROM sage.plan_event
  WHERE step_id=$1 AND plan_id=$2 AND plan_hash=$3 AND detail->>'setting'=$4
  AND detail->>'passed'='true' AND detail ? 'observed_at' AND detail->>'reason' LIKE $5)`,
		good.Steps[0].ID, good.ID, good.PlanHash, "random_page_cost", "%"+value+"%").Scan(&saved)
	if err != nil || !saved {
		t.Fatalf("successful check evidence missing: %v %v", saved, err)
	}
	f.tick()
	if f.manual.callCount() != 1 {
		t.Fatal("valid check did not unblock action")
	}
}

func TestBlockedPlanPrefixDoesNotStarve(t *testing.T) {
	f := newEngineFixture(t, "plan_stale_prefix")
	_, err := f.pool.Exec(f.ctx, `WITH p AS (
  INSERT INTO sage.plan(goal,origin,status,plan_hash,created_by)
  SELECT 'blocked','person','running',repeat('a',64),'test' FROM generate_series(1,500)
  RETURNING id)
  INSERT INTO sage.plan_step (plan_id,ordinal,kind,metric,expected_direction,expected_source,
   deadline_minutes,on_improved,on_no_change,on_regressed,on_inconclusive,on_expired,state)
  SELECT id,1,'action','time_per_call','down','none',60,'keep','keep','revert_step',
   'halt_ask','halt_ask','awaiting_approval' FROM p`)
	if err != nil {
		t.Fatal(err)
	}
	p := f.approved(chain(1, 101))
	f.tick()
	if f.manual.callCount() == 0 {
		f.tick()
	}
	if rt := f.step1(p.ID); rt.ActionLogID == nil || f.manual.callCount() != 1 {
		t.Fatalf("later plan starved: %+v", rt)
	}
}

func TestPackStepUsesRealApprovalFindingAndExecutor(t *testing.T) {
	r := newRealPlanOn(t, "pack_bridge")
	created := createPackBridge(t, r.store, "orders")
	r.tick(t)
	if r.indexValid(t, "idx_101_1") {
		t.Fatal("unapproved plan ran")
	}
	if _, err := r.store.Approve(r.ctx, created.ID, created.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	r.tick(t)
	rt := mustGet(t, r.store, created.ID).Steps[0].Runtime
	if rt.ActionLogID == nil || rt.QueueID == nil || !r.indexValid(t, "idx_101_1") {
		t.Fatalf("approved pack action: %+v", rt)
	}
	checkBridge(t, r, rt, created.Steps[0].ProposedSQL, created.PackHash)
	seedCounterWindows(t, r.pool, *rt.ExecutedAt)
	r.engine.cfg.Verdicts = NewDBVerdicts(r.pool)
	r.engine.cfg.Now = func() time.Time { return rt.ExecutedAt.Add(35 * time.Minute) }
	r.tick(t)
	r.judge(t, created.ID, verify.OutcomeImproved)
	r.tick(t)
	r.tick(t)
	got := mustGet(t, r.store, created.ID)
	if got.Status != StatusCompleted || got.Steps[0].Runtime.Verdict != OutcomeImproved {
		t.Fatalf("pack step not verified from persisted target measurements: %+v", got.Steps[0])
	}
}

func createPackBridge(t *testing.T, store *Store, db string) Plan {
	t.Helper()
	ctx := context.Background()
	_, err := store.pool.Exec(ctx, "CREATE TABLE public.orders (id bigint, c1 text)")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	pack, err := workpack.Build(ctx, store.pool, workpack.Request{Database: db,
		Window: workpack.DefaultWindowEnding(now), Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workpack.Save(ctx, store.pool, pack, now, "test"); err != nil {
		t.Fatal(err)
	}
	p := chain(1, 101)
	p.PackHash = pack.ContentSHA256
	s := &p.Steps[0]
	s.FindingID = nil
	s.Guardrails = nil
	s.EvidenceIDs = []string{"schema/table/public.orders"}
	s.ExpectedSource, s.ExpectedPct, s.OnUnverifiable = SourceNone, nil, ActionHaltAsk
	created, err := store.Create(ctx, p, NewDBResolver(store.pool, store.pool))
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func checkBridge(t *testing.T, r *realPlan, rt StepRuntime, operation, hash string) {
	t.Helper()
	var sql, sha string
	var id int64
	err := r.pool.QueryRow(context.Background(), `SELECT f.id,f.recommended_sql,f.detail->>'pack_hash'
  FROM sage.action_log l JOIN sage.action_queue q ON q.action_log_id=l.id
  JOIN sage.findings f ON f.id=l.finding_id AND f.id=q.finding_id
  WHERE l.id=$1 AND q.id=$2`, *rt.ActionLogID, *rt.QueueID).Scan(&id, &sql, &sha)
	if err != nil || id <= 0 || sha != hash || sql != operation {
		t.Fatalf("lost bridge id=%d sql=%q hash=%q err=%v", id, sql, sha, err)
	}
}

func TestIndeterminateStepNeverResumesAsKept(t *testing.T) {
	f := newEngineFixture(t, "plan_ambiguous")
	p := f.approved(chain(2, 101))
	st, _ := f.queuedStep(p)
	current := f.get(p.ID).Steps[0]
	if err := f.engine.haltUnknown(f.ctx, p, current, "indeterminate"); err != nil {
		t.Fatal(err)
	}
	err := f.store.Resume(f.ctx, p.ID, p.PlanHash, 7)
	if !errors.Is(err, ErrNotResumable) {
		t.Fatalf("unknown operation resumed: %v", err)
	}
	f.tick()
	got := f.get(p.ID)
	if got.Status != StatusHalted || got.Steps[0].ID != st.ID ||
		got.Steps[0].Runtime.State != StateHalted || f.manual.callCount() != 0 {
		t.Fatalf("indeterminate step advanced: %+v", got.Steps[0])
	}
}

func TestJudgingVoidsTamperedWatch(t *testing.T) {
	f := newEngineFixture(t, "plan_watch_tamper")
	p := f.approved(chain(2, 101))
	f.tick()
	f.tick()
	if _, err := f.pool.Exec(f.ctx, "UPDATE sage.plan_step SET deadline_minutes=15 WHERE id=$1",
		p.Steps[0].ID); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if got := f.get(p.ID); got.Status != StatusVoided || f.manual.callCount() != 1 {
		t.Fatalf("tampered watch advanced: %+v", got.Steps[0])
	}
}

func TestSparseCompanionCannotHideProtectedRegression(t *testing.T) {
	s := chain(1, 101).Steps[0]
	c := testCounters(time.Now())
	for _, ids := range [][]int64{{101, 102}, {102, 101}} {
		s.TargetQueryIDs = ids
		got := compareTargets(s.WithDefaults(), c.before.Series, c.after.Series, c.cut)
		if got.Verdict != "regressed" || got.Detail["targets"] == nil {
			t.Fatalf("lost veto on %v: %+v", ids, got)
		}
	}
}

func TestRejectUnsupportedCheckAndActionWatches(t *testing.T) {
	r := newFakeResolver()
	for _, tc := range []struct {
		name, code string
		step       Step
	}{
		{"unknown setting", CodeMetricInvalid, Step{Kind: KindCheck, Ordinal: 1,
			Metric: MetricReadback, Setting: "private_config", ExpectedDirection: DirectionNone,
			ExpectedSource: SourceNone, DeadlineMinutes: 5}},
		{"unsupported primary", CodeMetricInvalid, func() Step {
			s := indexStep(1, "idx_one", "id", 11, 101)
			s.Metric = MetricWALPerTuple
			return s
		}()},
		{"unsupported protected", CodeGuardrailInvalid, func() Step {
			s := indexStep(1, "idx_one", "id", 11, 101)
			s.Guardrails[0].Metric = MetricWALPerTuple
			return s
		}()},
	} {
		in := threeStepPlan()
		in.Steps[0] = tc.step
		if ps := validate(t, in, r); !hasCode(ps, tc.code, 1) {
			t.Errorf("%s accepted: %v", tc.name, codes(ps))
		}
	}
}

func TestRealGuardrailVetoRecoversOnlyTheApprovedIndex(t *testing.T) {
	r := newRealPlanOn(t, "protected_query")
	p := r.fixture(t)
	r.engine.cfg.Verdicts = NewDBVerdicts(r.pool)
	r.tick(t)
	if !r.indexValid(t, "idx_plan_a") {
		t.Fatal("missing first index")
	}
	s := mustGet(t, r.store, p.ID).Steps[0]
	seedCounterWindows(t, r.pool, *s.Runtime.ExecutedAt)
	r.engine.cfg.Now = func() time.Time { return s.Runtime.ExecutedAt.Add(35 * time.Minute) }
	r.tick(t)
	action := r.judge(t, p.ID, verify.OutcomeImproved)
	r.tick(t)
	r.tick(t)
	got := mustGet(t, r.store, p.ID)
	if got.Status != StatusHalted || got.Steps[0].Runtime.State != StateReverted ||
		got.Steps[0].Runtime.Verdict != OutcomeRegressed || got.Steps[1].Runtime.QueueID != nil ||
		r.indexValid(t, "idx_plan_a") || r.indexValid(t, "idx_plan_b") ||
		r.actionOutcome(t, action) != "rolled_back" {
		t.Fatalf("guardrail ignored: %v, states %v", got.Status, states(got))
	}
	var veto bool
	err := r.pool.QueryRow(r.ctx, `SELECT EXISTS(SELECT FROM sage.plan_event
  WHERE step_id=$1 AND detail->>'contract_hash'=$2
  AND detail #>> '{measurement,general_verdict}'='improved'
  AND detail #>> '{measurement,targets,101,breach}'='time_per_call')`,
		s.ID, p.PlanHash).Scan(&veto)
	if err != nil || !veto {
		t.Fatalf("no veto evidence %t: %v", veto, err)
	}
}

// This transaction lives only on the disposable plan database. Revocation
// and role switch are rolled back with the outer transaction.
func TestCheckPermissionLossLeavesFailureRecordable(t *testing.T) {
	f := newEngineFixture(t, "check_denied")
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err = tx.Exec(f.ctx, `REVOKE SELECT ON pg_catalog.pg_settings FROM PUBLIC;
 SET LOCAL ROLE pg_signal_backend`); err != nil {
		t.Fatal(err)
	}
	ok, why, err := readCheck(f.ctx, tx, checkStep(1, ""))
	if err != nil || ok || !strings.Contains(why, "inconclusive") ||
		!strings.Contains(why, "permission denied") {
		t.Fatalf("unexpected permission result: %t %s %v", ok, why, err)
	}
	var ready bool
	if err = tx.QueryRow(f.ctx, "SELECT true").Scan(&ready); err != nil || !ready {
		t.Fatalf("failed probe aborted the outer transaction: %v", err)
	}
}
