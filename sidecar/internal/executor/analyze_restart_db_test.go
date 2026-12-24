package executor

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Model a cold process by removing only this disposable table's completed
// mark. Leave every durable receipt and any in-flight reservation untouched.
func loseAnalyzeMemory(t *testing.T, e *Executor, obj string) {
	t.Helper()
	a, err := readAnalyzeTable(t.Context(), e.actionDB(), obj, 0)
	if err != nil {
		t.Fatal(err)
	}
	key := e.analyzeKey(a)
	recentAnalyzesMu.Lock()
	defer recentAnalyzesMu.Unlock()
	if activeAnalyzes[key] || recentAnalyzes[key].IsZero() {
		t.Fatal("expected a completed physical cooldown before simulating restart")
	}
	delete(recentAnalyzes, key)
}

func restartProposal(e *Executor, obj string) custodianRun {
	p := CustodianProposal{Feature: "maintenance", SQL: "ANALYZE " + obj, TargetObjects: []string{obj}}
	return custodianRun{executor: e, proposal: p, finding: custodianFinding(p)}
}

func requireRestartReceipt(t *testing.T, pool *pgxpool.Pool, first int64) {
	t.Helper()
	var total, confirmed, actions int
	err := pool.QueryRow(t.Context(), `SELECT count(*),count(*) FILTER (WHERE
    x.action_id=$1 AND x.state='recorded' AND x.settled_at IS NOT NULL
    AND x.operation=a.sql_executed AND a.before_state->'analyze_execution'->>'verified'='true'
    AND x.id::text=a.before_state->>'execution_attempt_id'),
    (SELECT count(*) FROM sage.action_log)
    FROM sage.execution_attempt x LEFT JOIN sage.action_log a ON x.action_id=a.id`, first).
		Scan(&total, &confirmed, &actions)
	if err != nil || total != 1 || confirmed != 1 || actions != 1 {
		t.Fatalf("attempts=%d confirmed=%d actions=%d err=%v", total, confirmed, actions, err)
	}
}

func TestAnalyzeRestartCustodian(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	const table = "public.cold_sales"
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_sales(id int)")
	r := restartProposal(concExecutor(t, pool, 500), table)
	id, err := r.execute(ctx, ActionPolicyDecision{})
	if err != nil || id <= 0 {
		t.Fatalf("initial custodian id=%d err=%v", id, err)
	}
	requireRestartReceipt(t, pool, id)
	loseAnalyzeMemory(t, r.executor, table)
	mustExec(t, pool, ctx, "ALTER TABLE public.cold_sales RENAME TO cold_sales_new")
	next := restartProposal(concExecutor(t, pool, 500), "public.cold_sales_new")
	second, err := next.execute(ctx, ActionPolicyDecision{})
	if second != 0 || !errors.Is(err, ErrActionWithheld) ||
		!strings.Contains(err.Error(), "cooldown") {
		t.Errorf("custodian after restart id=%d err=%v", second, err)
	}
	requireRestartReceipt(t, pool, id)
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_sales(id int)")
	expectAnalyzeAvailable(t, next.executor, table, true)
}

func TestAnalyzeRestartManual(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	mustExec(t, pool, ctx, "CREATE TABLE public.analyze_scope_orders(a int,b int)")
	first := scopedAnalyzeJob(t, pool, "blue")
	first.load(t, 100)
	id, err := first.manual(ctx)
	if id <= 0 || err != nil {
		t.Fatalf("initial manual id=%d err=%v", id, err)
	}
	requireRestartReceipt(t, pool, id)
	loseAnalyzeMemory(t, first.exec, first.obj)
	second := scopedAnalyzeJob(t, pool, "blue")
	again, err := second.manual(ctx)
	if again != 0 || !errors.Is(err, ErrActionWithheld) || !strings.Contains(err.Error(), "cooldown") {
		t.Errorf("manual after restart id=%d err=%v", again, err)
	}
	requireRestartReceipt(t, pool, id)
}

func TestAnalyzeRestartUnresolvedIsNeverRetried(t *testing.T) {
	for _, state := range []string{"indeterminate", "executed_but_unrecorded"} {
		t.Run(state, func(t *testing.T) { checkPendingAnalyze(t, state) })
	}
}

func checkPendingAnalyze(t *testing.T, state string) {
	t.Helper()
	ctx, pool := t.Context(), concDB(t)
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_unknown(id int)")
	r := restartProposal(concExecutor(t, pool, 500), "public.cold_unknown")
	_, before, err := r.beginCustodianEffect(ctx, ActionPolicyDecision{})
	if err != nil || before[attemptKey] == nil {
		t.Fatalf("initial intent=%v err=%v", before[attemptKey], err)
	}
	_, err = pool.Exec(ctx, `UPDATE sage.execution_attempt SET state=$1,
    started_at=now()-interval '2 days' WHERE id=$2`, state, before[attemptKey])
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, ctx, "ALTER TABLE public.cold_unknown RENAME TO cold_unknown_new")
	next := restartProposal(concExecutor(t, pool, 500), "public.cold_unknown_new")
	next.executor.cfg.Tuner.AnalyzeCooldownMinutes = 0
	id, err := next.execute(ctx, ActionPolicyDecision{})
	if id != 0 || RunUncertainty(err) != "" || !errors.Is(err, ErrActionWithheld) ||
		!errors.Is(err, ErrIndeterminate) ||
		!strings.Contains(err.Error(), "reconcile") {
		t.Errorf("unresolved work repeated id=%d err=%v", id, err)
	}
	var soleIntent bool
	err = pool.QueryRow(ctx, `SELECT COUNT(*)=1 AND bool_and(id=$1 AND state=$2)
    AND NOT EXISTS (SELECT FROM sage.action_log) FROM sage.execution_attempt`,
		before[attemptKey], state).Scan(&soleIntent)
	if err != nil || !soleIntent {
		t.Fatalf("unchanged intent=%v err=%v", soleIntent, err)
	}
}

func TestAnalyzeRestartExpiryAndRegistration(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	const table = "public.cold_history"
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_history(id int)")
	r := restartProposal(concExecutor(t, pool, 500), table)
	r.executor.WithDatabaseName("blue")
	id, err := r.execute(ctx, ActionPolicyDecision{})
	if id <= 0 || err != nil {
		t.Fatalf("initial id=%d err=%v", id, err)
	}
	loseAnalyzeMemory(t, r.executor, table)
	other := concExecutor(t, pool, 500)
	other.WithDatabaseName("green")
	expectAnalyzeAvailable(t, other, table, true)
	r.executor.cfg.Tuner.AnalyzeCooldownMinutes = 0
	expectAnalyzeAvailable(t, r.executor, table, true)
	r.executor.cfg.Tuner.AnalyzeCooldownMinutes = 60
	expectAnalyzeAvailable(t, r.executor, table, false)
	mustExec(t, pool, ctx, "UPDATE sage.action_log SET executed_at=now()-interval '61 minutes'")
	mustExec(t, pool, ctx, `UPDATE sage.execution_attempt SET
     started_at=now()-interval '62 minutes',settled_at=now()-interval '61 minutes'`)
	expectAnalyzeAvailable(t, r.executor, table, true)
}

func TestAnalyzeRestartMissingLedger(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_legacy(id int)")
	mustExec(t, pool, ctx, "ALTER TABLE sage.execution_attempt RENAME TO missing_attempt")
	e := concExecutor(t, pool, 500)
	const table = "public.cold_legacy"
	_, err := e.analyzeAdmission(ctx, "ANALYZE "+table, table, nil)
	if !errors.Is(err, errAnalyzeGuard) || !strings.Contains(err.Error(), "execution history") {
		t.Fatalf("missing execution ledger did not fail closed: %v", err)
	}
}

func TestAnalyzeRestartStatistics(t *testing.T) {
	fx := newStatsFixture(t)
	fx.exec.WithDatabaseName("blue")
	obj := "public." + fx.table
	if id, err := fx.run(t, ""); id <= 0 || err != nil || !fx.statisticsBuilt(t) {
		t.Fatalf("committed statistics id=%d err=%v", id, err)
	}
	loseAnalyzeMemory(t, fx.exec, obj)
	cold := concExecutor(t, fx.pool, 500)
	cold.WithDatabaseName("blue")
	expectAnalyzeAvailable(t, cold, obj, false)
	other := concExecutor(t, fx.pool, 500)
	other.WithDatabaseName("green")
	expectAnalyzeAvailable(t, other, obj, true)
}

func TestAnalyzeRestartFailedAttemptIsRetryable(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	const table = "public.cold_retry"
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_retry(id int)")
	r := restartProposal(concExecutor(t, pool, 300), table)
	release := holdLock(t, ctx, pool, table, "SHARE UPDATE EXCLUSIVE")
	first, err := r.execute(ctx, ActionPolicyDecision{})
	release()
	if first <= 0 || !errors.Is(err, ErrLockNotAvailable) {
		t.Fatalf("expected a failed SQL attempt, id=%d err=%v", first, err)
	}
	retry := restartProposal(concExecutor(t, pool, 500), table)
	second, err := retry.execute(ctx, ActionPolicyDecision{})
	if second <= first || err != nil {
		t.Fatalf("retry id=%d err=%v", second, err)
	}
	var states bool
	err = pool.QueryRow(ctx, `SELECT count(*)=2 AND
    count(*) FILTER(WHERE state='failed' AND action_id=$1)=1 AND
    count(*) FILTER(WHERE state='recorded' AND action_id=$2)=1
    FROM sage.execution_attempt`, first, second).Scan(&states)
	if err != nil || !states {
		t.Fatalf("expected failed and recorded attempts: %v %v", states, err)
	}
}

func TestAnalyzeRestartUnverifiedReceiptNeedsReview(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	const table = "public.cold_ambiguous"
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_ambiguous(id int)")
	r := restartProposal(concExecutor(t, pool, 500), table)
	id, err := r.execute(ctx, ActionPolicyDecision{})
	if err != nil || id <= 0 {
		t.Fatalf("initial receipt id=%d err=%v", id, err)
	}
	loseAnalyzeMemory(t, r.executor, table)
	tag, err := pool.Exec(ctx, `UPDATE sage.action_log SET before_state=jsonb_set(
   before_state,'{analyze_execution,verified}','false') WHERE id=$1`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("remove proof: %v %v", tag, err)
	}
	next := restartProposal(concExecutor(t, pool, 500), table)
	second, err := next.execute(ctx, ActionPolicyDecision{})
	if second != 0 || RunUncertainty(err) != "" || !errors.Is(err, ErrIndeterminate) ||
		!errors.Is(err, ErrActionWithheld) ||
		!strings.Contains(err.Error(), "reconcile") {
		t.Fatalf("unverified receipt must be reviewed, id=%d err=%v", second, err)
	}
	var attempts int
	err = pool.QueryRow(ctx, "SELECT count(*) FROM sage.execution_attempt").Scan(&attempts)
	if err != nil || attempts != 1 {
		t.Fatalf("attempts=%d err=%v", attempts, err)
	}
}

func TestAnalyzeRestartBrokenReceipt(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	const table = "public.cold_invalid"
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_invalid(id int)")
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_unrelated(id int)")
	r := restartProposal(concExecutor(t, pool, 500), table)
	id, err := r.execute(ctx, ActionPolicyDecision{})
	if err != nil || id <= 0 {
		t.Fatalf("initial receipt id=%d err=%v", id, err)
	}
	loseAnalyzeMemory(t, r.executor, table)
	cold := concExecutor(t, pool, 500)
	for _, raw := range []string{"", `"not an ID"`, `{"id":1}`, "null", "-10", "1.2",
		"9223372036854775808", "99999999999999999999999999", "2"} {
		tag, err := pool.Exec(ctx, `UPDATE sage.action_log SET before_state=CASE
    WHEN $2::text='' THEN before_state-'execution_attempt_id'
    ELSE jsonb_set(before_state,'{execution_attempt_id}',$2::text::jsonb) END
    WHERE id=$1`, id, raw)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("corrupt receipt: %v %v", tag, err)
		}
		_, err = cold.analyzeAdmission(ctx, "ANALYZE "+table, table, nil)
		if !errors.Is(err, ErrIndeterminate) {
			t.Errorf("invalid ID %q admission: %v", raw, err)
		}
		expectAnalyzeAvailable(t, cold, "public.cold_unrelated", true)
	}
}

func TestAnalyzeRestartStaleOpenName(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	const table = "public.cold_reused"
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_reused(id int)")
	r := restartProposal(concExecutor(t, pool, 500), table)
	_, before, err := r.beginCustodianEffect(ctx, ActionPolicyDecision{})
	if err != nil || before[attemptKey] == nil {
		t.Fatalf("initial intent=%v err=%v", before[attemptKey], err)
	}
	mustExec(t, pool, ctx, "ALTER TABLE public.cold_reused RENAME TO cold_original")
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_reused(id int)")
	cold := concExecutor(t, pool, 500)
	// The final durable operation fence remains in force. The physical history
	// check alone should never attribute the old table's attempt to its replacement.
	expectAnalyzeAvailable(t, cold, table, true)
	_, err = cold.analyzeAdmission(ctx, "ANALYZE public.cold_original", "public.cold_original", nil)
	if !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("old physical target unguarded: %v", err)
	}
	mustExec(t, pool, ctx, "UPDATE sage.execution_attempt SET pre_state='{}'")
	_, err = cold.analyzeAdmission(ctx, "ANALYZE "+table, table, nil)
	if !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("legacy open name unguarded: %v", err)
	}
}

func TestAnalyzeRestartHistoryTimeout(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	const table = "public.cold_timeout"
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_timeout(id int)")
	r := restartProposal(concExecutor(t, pool, 300), table)
	var decision int64
	err := pool.QueryRow(ctx, `INSERT INTO sage.decision
      (feature,intent,target_objects,verdict,risk_tier,reason,evidence_id)
      VALUES ('analyze','analyze',jsonb_build_array($1::text),'execute','safe',
      'authorized',$2) RETURNING id`, table, "history-"+table).Scan(&decision)
	if err != nil {
		t.Fatal(err)
	}
	release := holdLock(t, ctx, pool, "sage.execution_attempt", "ACCESS EXCLUSIVE")
	d := ActionPolicyDecision{DecisionID: decision, Decision: PolicyDecisionExecute}
	id, err := r.execute(ctx, d)
	release()
	if id != 0 || RunUncertainty(err) != "" || !errors.Is(err, ErrActionWithheld) ||
		errors.Is(err, ErrIndeterminate) ||
		!strings.Contains(err.Error(), "execution history") {
		t.Fatalf("ledger timeout before dispatch id=%d err=%v", id, err)
	}
	var untouched bool
	err = pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM sage.execution_attempt)
    AND NOT EXISTS(SELECT FROM sage.action_log) AND analyze_count=0
    FROM pg_stat_user_tables WHERE relid='public.cold_timeout'::regclass`).Scan(&untouched)
	if err != nil || !untouched {
		t.Fatalf("timeout reached dispatch, untouched=%v err=%v", untouched, err)
	}
	verdict, reason, detail := vpDecisionRow(t, ctx, pool, decision)
	if verdict != "blocked" || reason != reasonCapabilityUnverified ||
		!strings.Contains(detail, "execution history") {
		t.Fatalf("ledger timeout decision %s/%s detail=%q", verdict, reason, detail)
	}
	t.Logf("ledger timeout decision %s/%s, %s", verdict, reason, detail)
}

func TestAnalyzeRestartMissingAttempt(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	const table = "public.cold_missing"
	mustExec(t, pool, ctx, "CREATE TABLE public.cold_missing(id int)")
	r := restartProposal(concExecutor(t, pool, 500), table)
	id, err := r.execute(ctx, ActionPolicyDecision{})
	if id <= 0 || err != nil {
		t.Fatalf("initial receipt id=%d err=%v", id, err)
	}
	requireRestartReceipt(t, pool, id)
	loseAnalyzeMemory(t, r.executor, table)
	tag, err := pool.Exec(ctx, "DELETE FROM sage.execution_attempt WHERE action_id=$1", id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("remove old attempt: %v %v", tag, err)
	}
	next := restartProposal(concExecutor(t, pool, 500), table)
	second, err := next.execute(ctx, ActionPolicyDecision{})
	if second != 0 || !errors.Is(err, ErrIndeterminate) || RunUncertainty(err) != "" ||
		!errors.Is(err, ErrActionWithheld) {
		t.Fatalf("missing prior attempt allowed a new execution id=%d err=%v", second, err)
	}
	var untouched bool
	err = pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM sage.execution_attempt)
    AND count(*)=1 AND bool_and(id=$1) FROM sage.action_log`, id).Scan(&untouched)
	if err != nil || !untouched {
		t.Fatalf("prior action unchanged=%v err=%v", untouched, err)
	}
}

func TestAnalyzeRestartNoObserver(t *testing.T) {
	e := &Executor{}
	err := e.analyzeHistory(t.Context(), analyzeAdmission{}, 0)
	if !errors.Is(err, errAnalyzeGuard) || !strings.Contains(err.Error(), "execution history") ||
		RunUncertainty(err) != "" {
		t.Fatalf("nil ledger must block before any effect: %v", err)
	}
}
