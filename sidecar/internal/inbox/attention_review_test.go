package inbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

func seedAttentionReview(t *testing.T, p *pgxpool.Pool, db, state string) int64 {
	t.Helper()
	id := scalarInt(t, p, `INSERT INTO sage.review_run
 (database_name,kind,rubric_version,status,finished_at)
 VALUES ($1,'review','v1','done',now()) RETURNING id`, db)
	return scalarInt(t, p, `INSERT INTO sage.review_investigation
 (run_id,database_name,profile,model,prompt,state,owner,lease_until,
 deadline,next_wake,remaining_calls,remaining_tokens,physical_database,
 database_oid,reviewer_oid,history_id,reason)
 SELECT $1,$2,'review_telemetry_v1','model','prompt',$3,'owner',now(),
 now()+interval '2 hours',now()-interval '20 minutes',1,1,
 current_database(),d.oid,r.oid,0,'PRIVATE_TEST_REASON'
 FROM pg_database d,pg_roles r WHERE d.datname=current_database() AND r.rolname=current_user
 RETURNING run_id`, id, db, state)
}

func attentionStage(t *testing.T, p *pgxpool.Pool, id int64, name, state string,
	attempt int, output string) {
	t.Helper()
	mustExec(t, p, `INSERT INTO sage.review_stage_run
 (run_id,stage,attempt,owner,state,reason,output,started_at)
 VALUES($1,$2,$3,'owner',$4,'PRIVATE_TEST_REASON',$5::jsonb,now()-interval '5 minutes')`,
		id, name, attempt, state, output)
}

func wantReviewTask(t *testing.T, svc *Service, cat string) *Attention {
	t.Helper()
	r := readAttention(t, svc, "orders")
	if r.LowerBound || len(r.Errors) != 0 {
		t.Fatalf("read unexpectedly failed for %q: %v", cat, r.Errors)
	}
	if cat == "" {
		if r.Total != 0 {
			t.Fatalf("healthy or foreign work leaked: %d", r.Total)
		}
		return nil
	}
	if r.Total != 1 || r.Items[0].Attention == nil || r.Items[0].Attention.Category != cat {
		t.Fatalf("expected a single %s, got %d", cat, r.Total)
	}
	it := r.Items[0]
	raw, err := json.Marshal(it)
	if err != nil || strings.Contains(string(raw), "PRIVATE_TEST") || it.Actionable ||
		it.Href != "#/review?db=orders&run="+it.Attention.RunID {
		t.Fatal("review included untrusted data, lost its link or became actionable")
	}
	return it.Attention
}

func TestAttentionReviewScheduleAndRoleScope(t *testing.T) {
	p := inboxDB(t, "attention_review")
	svc := attentionSvc(&fleet.DatabaseInstance{Name: "orders", Pool: p})
	_ = seedAttentionReview(t, p, "someone_else", "waiting_operator")
	id := seedAttentionReview(t, p, "orders", "waiting_observation")
	a := wantReviewTask(t, svc, "observation_overdue")
	if a.Owner != "operator" || a.Task != "inspect" || a.RunID != fmt.Sprint(id) {
		t.Fatal("missing observation task or receipt")
	}
	for _, age := range []string{"1 minute", "-5 minutes"} {
		mustExec(t, p, `UPDATE sage.review_investigation SET next_wake=now()-$2::interval
   WHERE run_id=$1`, id, age)
		wantReviewTask(t, svc, "")
	}
	mustExec(t, p, `UPDATE sage.review_investigation SET next_wake=NULL WHERE run_id=$1`, id)
	wantReviewTask(t, svc, "")
	mustExec(t, p, `UPDATE sage.review_investigation SET state='waiting_operator'
  WHERE run_id=$1`, id)
	if got := wantReviewTask(t, svc, "review_paused"); got.Owner != "admin" || got.Task != "review" {
		t.Fatal("paused investigation lost admin responsibility")
	}
	mustExec(t, p, `UPDATE sage.review_investigation SET deadline=now() WHERE run_id=$1`, id)
	wantReviewTask(t, svc, "")
	mustExec(t, p, `UPDATE sage.review_investigation SET deadline=now()+interval '2 hours',
  history_id=321 WHERE run_id=$1`, id)
	wantReviewTask(t, svc, "")
	mustExec(t, p, `UPDATE sage.review_investigation SET history_id=0,reviewer_oid=0
 WHERE run_id=$1`, id)
	wantReviewTask(t, svc, "")
	mustExec(t, p, `UPDATE sage.review_investigation SET reviewer_oid=current_user::regrole::oid,
  database_oid=0 WHERE run_id=$1`, id)
	wantReviewTask(t, svc, "")
}

func TestAttentionReviewOnlyOverdueTypedLockCheck(t *testing.T) {
	p := inboxDB(t, "attention_lock")
	svc := attentionSvc(&fleet.DatabaseInstance{Name: "orders", Pool: p})
	id := seedAttentionReview(t, p, "orders", "queued")
	wantReviewTask(t, svc, "")
	mustExec(t, p, `UPDATE sage.review_investigation SET discovery=jsonb_build_object(
 'pilot',jsonb_build_object('status','observe','run_id',run_id,
 'physical_database',physical_database,'database_oid',database_oid::bigint,
 'database',database_name,'advisory_only',true,
 'decision','Wait for conflicting table locks to clear, then recheck the target.'))
 WHERE run_id=$1`, id)
	wantReviewTask(t, svc, "")
	attentionStage(t, p, id, "lock_recheck", "done", 1, `{}`)
	a := wantReviewTask(t, svc, "lock_overdue")
	if a.Owner != "operator" || a.Task != "inspect" {
		t.Fatal("incorrect lock check ownership")
	}
	mustExec(t, p, `UPDATE sage.review_investigation SET next_wake=now() WHERE run_id=$1`, id)
	wantReviewTask(t, svc, "")
	mustExec(t, p, `UPDATE sage.review_investigation SET next_wake=now()-interval '1 hour',
 discovery=jsonb_set(discovery,'{pilot,database}','"different"') WHERE run_id=$1`, id)
	wantReviewTask(t, svc, "")
}

func TestAttentionReviewCloneCleanupAfterCancellationAndMissingReceipt(t *testing.T) {
	p := inboxDB(t, "attention_clone")
	svc := attentionSvc(&fleet.DatabaseInstance{Name: "orders", Pool: p})
	id := seedAttentionReview(t, p, "orders", "cancelled")
	attentionStage(t, p, id, "experiment_requested", "done", 1, `"PRIVATE_TEST_REQUEST"`)
	a := wantReviewTask(t, svc, "clone_cleanup")
	if a.Owner != "admin" || a.Task != "inspect" || a.ReceiptID != "" {
		t.Fatal("missing result lost the cleanup responsibility or invented a receipt")
	}
	attentionStage(t, p, id, "experiment", "partial", 1,
		`{"receipt_id":9223372036854775807,"cleaned":false,"reason":"PRIVATE_TEST_TEXT"}`)
	a = wantReviewTask(t, svc, "clone_cleanup")
	if a.ReceiptID != "9223372036854775807" {
		t.Fatal("lost exact receipt")
	}
	attentionStage(t, p, id, "experiment", "partial", 2, `{"cleaned":true,"receipt_id":99}`)
	wantReviewTask(t, svc, "")
	attentionStage(t, p, id, "experiment_requested", "done", 3, `"candidate"`)
	if wantReviewTask(t, svc, "clone_cleanup").ReceiptID != "" {
		t.Fatal("older receipt covered a newer request")
	}
	attentionStage(t, p, id, "experiment", "partial", 3, `{"clone_state":"not_started"}`)
	wantReviewTask(t, svc, "")
	mustExec(t, p, `UPDATE sage.review_investigation SET state='investigating',revision=4
  WHERE run_id=$1`, id)
	attentionStage(t, p, id, "experiment_requested", "done", 4, `"current"`)
	mustExec(t, p, `UPDATE sage.review_stage_run SET started_at=now()
  WHERE run_id=$1 AND attempt=4`, id)
	wantReviewTask(t, svc, "")
}

// Pure boundary coverage. The same projection is exercised with real receipts above.
func TestAttentionReviewBoundaryAndNoNoise(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	v := &coordinator.View{RunID: 1, Deadline: now.Add(time.Hour), State: "waiting_observation"}
	for _, delta := range []time.Duration{-1, 0, 1} {
		when := now.Add(-15*time.Minute - delta)
		v.NextWake = &when
		it := reviewAttention("orders", v, now, now)
		if (it != nil) != (delta > 0) {
			t.Fatalf("15-minute check grace misapplied to offset %d", delta)
		}
	}
	for _, state := range []string{"queued", "failed", "cancelled", "inconclusive", "concluded",
		"expired", "investigating", "unknown"} {
		v.State = state
		if reviewAttention("orders", v, now, now) != nil {
			t.Fatalf("%s alone does not require a decision", state)
		}
	}
}

func TestAttentionReviewCleanupPreservesLinkedRecovery(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	start, recent := now.Add(-2*time.Hour), 250.0
	d := coordinator.Discovery{QueryID: "-8", Source: "sage.query_rollup_hourly",
		From: &start, To: &now, PriorExecMS: 500, RecentExecMS: &recent, PriorCalls: 500, Calls: 100,
		Ratio: 2.5, PriorPairs: 2, RecentPairs: 2}
	d.Pilot = &coordinator.Pilot{RunID: 7, Database: "orders", QueryID: d.QueryID,
		AdvisoryOnly: true, Status: "proposed", Revision: "r", Proposal: &coordinator.IndexAdvice{},
		Calls: d.Calls, Ratio: d.Ratio, From: start, To: now}
	v := &coordinator.View{RunID: 7, State: "concluded", Discovery: d,
		Plan: &bridge.Link{Revision: "r", PlanHash: "p", PlanID: 18, StepState: "pending",
			Status: "proposed", ExpiresAt: now.Add(time.Hour)},
		Stages: []coordinator.Stage{{Name: "experiment_requested", State: "done", Attempt: 2}}}
	it := reviewAttention("orders", v, now, now)
	if it == nil || it.Attention.Change != "pending" || it.Attention.PlanID != "18" ||
		it.Attention.Owner != "admin" {
		t.Fatal("cleanup hid a pending change or lost its scope")
	}
	id := int64(42)
	v.Plan.ActionID = &id
	v.Plan.Status, v.Plan.StepState, v.Plan.Verdict = "halted", "failed", "regressed"
	it = reviewAttention("orders", v, now, now)
	if it == nil || it.Attention.Owner != "operator" || it.Attention.Task != "recover" ||
		it.Attention.ActionID != "42" || it.Attention.Change != "settled" ||
		!strings.Contains(it.Why, "clone") || it.Actionable {
		t.Fatal("clone cleanup displaced a failed reversal or the linked action")
	}
}

type attentionQueries struct{ n atomic.Int32 }

func (q *attentionQueries) TraceQueryStart(ctx context.Context, _ *pgx.Conn,
	_ pgx.TraceQueryStartData) context.Context {
	q.n.Add(1)
	return ctx
}
func (*attentionQueries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAttentionReviewHistoryDoesNotBuryCleanupOrFanOut(t *testing.T) {
	p := inboxDB(t, "attention_old_clone")
	old := seedAttentionReview(t, p, "orders", "cancelled")
	attentionStage(t, p, old, "experiment_requested", "done", 1, `{}`)
	mustExec(t, p, `WITH grades AS (
 INSERT INTO sage.review_run(database_name,kind,rubric_version,status,finished_at)
 SELECT 'orders','review','v1','done',now() FROM generate_series(1,220)
 RETURNING id), reviews AS (
 INSERT INTO sage.review_investigation
 (run_id,database_name,profile,model,prompt,state,owner,lease_until,deadline,
  remaining_calls,remaining_tokens,physical_database,database_oid,reviewer_oid,history_id)
 SELECT id,'orders','review_telemetry_v1','model','prompt','concluded','owner',
 now(),now(),1,1,current_database(),(SELECT oid FROM pg_database WHERE datname=current_database()),
 current_user::regrole::oid,0 FROM grades RETURNING run_id)
 INSERT INTO sage.review_stage_run(run_id,stage,attempt,owner,state,reason,output,started_at)
 SELECT run_id,'experiment',1,'owner','partial','x',CASE WHEN run_id%2=0
 THEN '{"clone_state":"not_started"}'::jsonb ELSE '{"cleaned":true}'::jsonb END,now()
 FROM reviews`)
	counter := &attentionQueries{}
	cfg := p.Config()
	cfg.ConnConfig.Tracer = counter
	cfg.MaxConns = 1
	single, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(single.Close)
	svc := attentionSvc(&fleet.DatabaseInstance{Name: "orders", Pool: single})
	got := wantReviewTask(t, svc, "clone_cleanup")
	if got.RunID != fmt.Sprint(old) || counter.n.Load() > 5 {
		t.Fatalf("old incident lost or idle history expanded into %d queries", counter.n.Load())
	}
}

func TestAttentionSourcesPreservePrioritiesAndCensus(t *testing.T) {
	src := func(id, db, category string) Source {
		return FleetWide(func(context.Context, string) ([]Item, error) {
			return []Item{{ID: id, Database: db, Attention: &Attention{Category: category}}}, nil
		})
	}
	jobs := []Source{src("pause", "a", "review_paused"), src("attempt", "b", "execution_uncertain")}
	sources := allFixed()
	sources[KindPlanApproval] = SourceFunc(func(_ context.Context, db string) ([]Item, error) {
		if db != "b" {
			return nil, nil
		}
		return []Item{{ID: "rollback", Recovery: &changeplan.Recovery{State: "failed"}}}, nil
	})
	svc := &Service{Sources: sources, Attention: jobs}
	req := Request{Databases: []string{"a", "b"},
		Kinds: []Kind{KindPlanApproval, KindAdvice}, Limit: 2}
	got := svc.List(t.Context(), req)
	if got.Total != 5 || got.LowerBound || !got.Truncated || len(got.Items) != 2 ||
		got.Items[0].ID != "rollback" || got.Items[1].ID != "attempt" ||
		got.CountsByKind[KindAdvice] != 4 {
		t.Fatalf("risk order or census regressed: total=%d counts=%v", got.Total, got.CountsByKind)
	}
	req.Databases = []string{"a"}
	if got = svc.List(t.Context(), req); got.Total != 2 || got.Items[0].ID != "pause" {
		t.Fatal("fleet-wide attention leaked an unauthorized member")
	}
}

func TestAttentionReviewManyOutstandingReceiptsUseOneSnapshot(t *testing.T) {
	p := inboxDB(t, "attention_clone_history")
	mustExec(t, p, `WITH grades AS (
  INSERT INTO sage.review_run(database_name,kind,rubric_version,status,finished_at)
  SELECT 'orders','review','v1','done',now() FROM generate_series(1,201)
  RETURNING id), reviews AS (
  INSERT INTO sage.review_investigation
  (run_id,database_name,profile,model,prompt,state,owner,lease_until,deadline,
   remaining_calls,remaining_tokens,physical_database,database_oid,reviewer_oid,history_id)
  SELECT id,'orders','review_telemetry_v1','model','prompt','cancelled','owner',
   now(),now(),1,1,current_database(),
   (SELECT oid FROM pg_database WHERE datname=current_database()),
   current_user::regrole::oid,0 FROM grades RETURNING run_id)
  INSERT INTO sage.review_stage_run(run_id,stage,attempt,owner,state,reason,output,started_at)
  SELECT run_id,'experiment_requested',1,'owner','done','x','{}',now() FROM reviews`)
	counter := &attentionQueries{}
	cfg := p.Config()
	cfg.ConnConfig.Tracer = counter
	cfg.MaxConns = 1
	single, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(single.Close)
	svc := attentionSvc(&fleet.DatabaseInstance{Name: "orders", Pool: single})
	got := readAttention(t, svc, "orders")
	if got.Total != 200 || !got.Truncated || !got.LowerBound || len(got.Errors) != 0 ||
		counter.n.Load() > 5 {
		t.Fatalf("unbounded receipt reads or false cap, items=%d queries=%d errors=%v",
			got.Total, counter.n.Load(), got.Errors)
	}
}

func TestAttentionCensusYieldsToRegisteredObservation(t *testing.T) {
	census := &fakeCensus{props: censusProps()[:1]}
	makeSource := func(state string) Source {
		return FleetWide(func(context.Context, string) ([]Item, error) {
			a := &Attention{Category: "observe_only", RegistrationID: "202", State: state}
			return []Item{{Database: "a", ID: "member-202", Attention: a, Actionable: true,
				Class: "synthetic", Agent: "not-a-decision", Handle: "invalid"}}, nil
		})
	}
	for _, state := range []string{"failed", "identity_mismatch"} {
		svc := &Service{Sources: map[Kind]Source{KindAdvice: CensusAdvice(census)},
			Attention: []Source{makeSource(state)}}
		got := svc.List(t.Context(), Request{Kinds: []Kind{KindAdvice}, AllDatabases: true})
		if got.Total != 1 || got.Items[0].ID != "member-202" || got.Items[0].Actionable ||
			got.Items[0].Class != "" || got.Items[0].Agent != "" || got.Items[0].Handle != "" ||
			got.LowerBound != (state == "identity_mismatch") {
			t.Fatalf("legacy duplicate or invalid observation, state %s total %d", state, got.Total)
		}
	}
	if census.calls.Load() != 2 {
		t.Fatal("census must be queried once per request")
	}
}

func TestAttentionReviewMetaPartitionReplacement(t *testing.T) {
	p := inboxDB(t, "attention_history")
	i := &fleet.DatabaseInstance{Name: "orders", Pool: p, DatabaseID: 87}
	svc := attentionSvc(i)
	id := seedAttentionReview(t, p, "orders", "waiting_operator")
	mustExec(t, p, `UPDATE sage.review_investigation SET history_id=87 WHERE run_id=$1`, id)
	wantReviewTask(t, svc, "")
	history, err := histstore.NewMeta(p, 87)
	if err != nil {
		t.Fatal(err)
	}
	remove := histstore.Register(p, "orders", history)
	defer remove()
	wantReviewTask(t, svc, "review_paused")
	other, err := histstore.NewMeta(p, 88)
	if err != nil {
		t.Fatal(err)
	}
	defer histstore.Register(p, "orders", other)()
	got := readAttention(t, svc, "orders")
	if got.Total != 0 || !got.LowerBound || len(got.Errors) != 1 {
		t.Fatalf("new partition inherited the old work or appeared healthy: %d %v",
			got.Total, got.Errors)
	}
}

func TestAttentionReviewOutagePreservesExecutionAndRecovers(t *testing.T) {
	p := inboxDB(t, "attention_partial")
	svc := attentionSvc(&fleet.DatabaseInstance{Name: "orders", Pool: p})
	run := seedAttentionReview(t, p, "orders", "waiting_operator")
	insertAttention(t, p, "orders", "finding", "PRIVATE_TEST_OP", "2 days", nil)
	mustExec(t, p, `ALTER TABLE sage.review_stage_run RENAME TO hidden_stage`)
	lost := readAttention(t, svc, "orders")
	if lost.Total != 1 || !lost.LowerBound || len(lost.Errors) != 1 ||
		!strings.Contains(lost.Errors[0].Error, "investigation") ||
		lost.Items[0].Attention.Category != "execution_uncertain" {
		t.Fatalf("a review outage hid another source or did not identify the gap: %+v", lost.Errors)
	}
	mustExec(t, p, `ALTER TABLE sage.hidden_stage RENAME TO review_stage_run`)
	recovered := readAttention(t, svc, "orders")
	if recovered.Total != 2 || recovered.LowerBound || len(recovered.Errors) != 0 ||
		recovered.Items[1].Attention.RunID != fmt.Sprint(run) {
		t.Fatalf("a restored read failed to recover: %+v", recovered.Errors)
	}
}
