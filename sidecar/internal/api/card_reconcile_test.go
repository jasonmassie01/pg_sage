package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/store"
)

// These use the private disposable database from newRecoveryExecutor. A
// temporary trigger denies only result recording, after the real DDL ran.
// The restore case starts from a real interrupted monitor. The revert case
// starts with the matching withheld card and an actual created index.
func TestCardReconciliationHTTP(t *testing.T) {
	for _, kind := range []string{"restore", "revert", "revised", "unrelated", "write-failed"} {
		t.Run(kind, func(t *testing.T) {
			fx := newRecoveryExecutor(t)
			action := qaSingleIndexCard(t, fx, kind)
			h := fx.router(t, operatorUser())
			path := fmt.Sprintf("/api/v1/approvals/%d", fx.queueID)
			code, body := cardCall(t, h, http.MethodGet, path+"?database=orders", nil)
			c, _ := body["card"].(map[string]any)
			hash, _ := c["card_hash"].(string)
			if code != http.StatusOK || hash == "" || body["eligible"] != true {
				t.Fatalf("ineligible %s approval: HTTP %d %v", kind, code, body)
			}
			qaInterruptSettlement(t, fx)
			code, body = cardCall(t, h, http.MethodPost, path+"/approve?database=orders",
				map[string]any{"card_hash": hash})
			code, body = approvalReceipt(t, h, fx, code, body)
			if code != http.StatusOK || body["status"] != "executed_but_unrecorded" ||
				body["executed"] != true || body["ok"] != false || body["action_log_id"] != nil {
				t.Fatalf("expected an executed but unsettled inverse, HTTP %d %v", code, body)
			}
			qaAssertSingleRecovery(t, fx, action, "rolling_back", "executed_but_unrecorded")
			qaReconcileCard(t, fx, kind, action)
			code, body = cardCall(t, h, http.MethodPost, path+"/approve?database=orders",
				map[string]any{"card_hash": hash})
			if code != http.StatusConflict || body["executed"] == true {
				t.Fatalf("old approval replayed: HTTP %d %v", code, body)
			}
			qaCheckReconciledCard(t, fx, kind, action)
		})
	}
}

func qaReconcileCard(t *testing.T, fx *cardFixture, kind string, action int64) {
	t.Helper()
	ctx := t.Context()
	_, err := fx.pool.Exec(ctx, `UPDATE sage.action_log SET measured_at=now()-interval '1 day'
 WHERE id=$1 AND outcome='rolling_back'`, action)
	if err != nil {
		t.Fatal(err)
	}
	if kind == "write-failed" {
		// The trigger is still active. A second failed settlement must
		// leave the source and execution attempt unresolved together.
		fx.exec.RunCycle(ctx, false)
		qaAssertSingleRecovery(t, fx, action, "rolling_back", "executed_but_unrecorded")
	}
	_, err = fx.pool.Exec(ctx, "DROP TRIGGER qa_interrupt ON sage.action_queue")
	if err != nil {
		t.Fatal(err)
	}
	switch kind {
	case "revised":
		// The operation still matches. Only the immutable digest changes.
		_, err = fx.pool.Exec(ctx, `UPDATE sage.action_queue SET precondition_hash=repeat('b',64)
 WHERE id=$1`, fx.queueID)
		if err != nil {
			t.Fatal(err)
		}
	case "unrelated":
		qaUnrelatedCard(t, fx)
	}
	for range 2 {
		fx.exec.RunCycle(ctx, false)
	}
	qaCheckReconciledCard(t, fx, kind, action)
}

func qaCheckReconciledCard(t *testing.T, fx *cardFixture, kind string, action int64) {
	t.Helper()
	if kind == "revised" {
		qaAssertSingleRecovery(t, fx, action, "rolling_back", "executed_but_unrecorded")
		return
	}
	qaAssertSingleRecovery(t, fx, action, "rolled_back", "recorded")
	if kind == "revert" {
		var status string
		err := fx.pool.QueryRow(t.Context(), `SELECT verification_status
 FROM sage.action_queue WHERE action_log_id=$1 AND id<>$2 AND status='executed'`,
			action, fx.queueID).Scan(&status)
		if err != nil || status != "reverted" {
			t.Fatalf("forward card after verified undo: status=%q err=%v", status, err)
		}
	}
}

// Identical finding, SQL, proposal identity and operation. Only the queue
// identity differs. Never settle by SQL, finding or source alone.
func qaUnrelatedCard(t *testing.T, fx *cardFixture) {
	t.Helper()
	var id int
	var before string
	err := fx.pool.QueryRow(t.Context(), `INSERT INTO sage.action_queue AS x
 (finding_id, proposed_sql, rollback_sql, action_type, action_risk, identity_key,
 status, verification_status, decided_by, decided_at, expires_at, precondition_hash)
 SELECT finding_id, proposed_sql, rollback_sql, action_type, action_risk, identity_key,
 status, verification_status, decided_by, decided_at, expires_at, precondition_hash
 FROM sage.action_queue WHERE id=$1 RETURNING id,to_jsonb(x)::text`,
		fx.queueID).Scan(&id, &before)
	if err != nil || id == fx.queueID {
		t.Fatalf("create unrelated receipt: %v", err)
	}
	t.Cleanup(func() {
		var after string
		err := fx.pool.QueryRow(context.Background(), `SELECT to_jsonb(q)::text
 FROM sage.action_queue q WHERE id=$1`, id).Scan(&after)
		if err != nil || after != before {
			t.Errorf("unrelated approval was touched: %v", err)
		}
	})
}

func qaSingleIndexCard(t *testing.T, fx *cardFixture, kind string) int64 {
	t.Helper()
	ctx := t.Context()
	if kind == "revert" {
		return qaQueueIndexRevert(t, fx)
	}
	id := seedInterruptedDrop(t, fx)
	if err := executor.SetEmergencyStop(ctx, fx.pool, true, "fixture"); err != nil {
		t.Fatal(err)
	}
	fx.exec.RunCycle(ctx, false)
	awaitRegressedDrop(t, fx, id)
	if err := executor.SetEmergencyStop(ctx, fx.pool, false, "fixture"); err != nil {
		t.Fatal(err)
	}
	items, err := store.NewActionStore(fx.pool).ListPendingByFinding(ctx, fx.findingID)
	if err != nil || len(items) != 1 || items[0].ProposedSQL != restoreOperation {
		t.Fatalf("missing interrupted monitor's restore card: %v %v", items, err)
	}
	fx.queueID = items[0].ID
	return id
}

func qaQueueIndexRevert(t *testing.T, fx *cardFixture) int64 {
	t.Helper()
	ctx := t.Context()
	const build = "CREATE INDEX CONCURRENTLY qa_idx ON public.qa_orders (id)"
	const drop = "DROP INDEX CONCURRENTLY IF EXISTS public.qa_idx"
	if _, err := fx.pool.Exec(ctx, "CREATE TABLE public.qa_orders (id int)"); err != nil {
		t.Fatal(err)
	}
	err := fx.pool.QueryRow(ctx, `INSERT INTO sage.findings(category,severity,object_type,
 object_identifier,title,detail,recommended_sql,rollback_sql)
 VALUES ('missing_index','warning','index','public.qa_idx','QA index','{}',$1,$2)
 RETURNING id`, build, drop).Scan(&fx.findingID)
	if err != nil {
		t.Fatal(err)
	}
	actor := operatorUser().ID
	id, err := fx.exec.ExecuteManual(ctx, fx.findingID, build, drop, &actor)
	if err != nil || id <= 0 {
		t.Fatalf("create index: %d %v", id, err)
	}
	// The forward and inverse approvals share one log ID, but have opposite verdicts.
	_, err = fx.pool.Exec(ctx, `INSERT INTO sage.action_queue
 (finding_id, proposed_sql, rollback_sql, action_risk, action_log_id, status, verification_status)
 VALUES ($1,$2,$3,'high',$4,'executed','monitoring')`, fx.findingID, build, drop, id)
	if err != nil {
		t.Fatal(err)
	}
	var inverse string
	err = fx.pool.QueryRow(ctx, `UPDATE sage.action_log SET outcome='rollback_skipped'
 WHERE id=$1 RETURNING rollback_sql`, id).Scan(&inverse)
	if err != nil || inverse == "" {
		t.Fatalf("mark withheld: %q %v", inverse, err)
	}
	fx.queueID, err = store.NewActionStore(fx.pool).ProposeWithMetadata(ctx, nil,
		fx.findingID, inverse, "", "high", store.ActionProposalMetadata{
			ActionType: executor.ActionTypeRevertAction, RevertsActionID: id,
			IdentityKey:    fmt.Sprintf("revert_action:action:%d", id),
			PolicyDecision: executor.PolicyDecisionQueueApproval, VerificationStatus: "not_started",
		})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func qaInterruptSettlement(t *testing.T, fx *cardFixture) {
	t.Helper()
	_, err := fx.pool.Exec(t.Context(), `CREATE FUNCTION public.qa_interrupt() RETURNS trigger
 LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'QA settlement failure'; END $$;
 CREATE TRIGGER qa_interrupt BEFORE UPDATE ON sage.action_queue FOR EACH ROW
 WHEN (NEW.status='executed') EXECUTE FUNCTION public.qa_interrupt()`)
	if err != nil {
		t.Fatal(err)
	}
}

func qaAssertSingleRecovery(t *testing.T, fx *cardFixture, action int64,
	outcome, state string) {
	t.Helper()
	var status, verification string
	var linked int64
	var exact bool
	err := fx.pool.QueryRow(t.Context(), `SELECT q.status, q.verification_status,
 COALESCE(q.action_log_id,0), a.outcome=$3 AND x.state=$4
 AND (x.pre_state->'proposal'->>'queue_id')::int=q.id
 AND (SELECT count(*) FROM sage.execution_attempt WHERE source_action_id=a.id)=1
 AND ($4<>'recorded' OR x.action_id=a.id)
 FROM sage.action_queue q JOIN sage.action_log a ON a.id=$1
 JOIN sage.execution_attempt x ON x.source_action_id=a.id AND x.effect_kind='recovery'
 WHERE q.id=$2`, action, fx.queueID, outcome, state).Scan(&status, &verification, &linked, &exact)
	if err != nil || !exact {
		t.Fatalf("expected %s with one %s recovery bound to the card: %v", outcome, state, err)
	}
	t.Logf("action=%s recovery=%s card=%s verification=%s link=%d",
		outcome, state, status, verification, linked)
	if state == "executed_but_unrecorded" &&
		(status != state || verification != state || linked != 0) {
		t.Fatalf("partial settlement of an unresolved recovery: action=%d queue=%d",
			action, fx.queueID)
	}
	if state == "recorded" &&
		(status != "executed" || linked != action || verification != "verified") {
		t.Fatalf("confirmed recovery left a stale approval card, action=%d queue=%d",
			action, fx.queueID)
	}
}
