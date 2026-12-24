package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/store"
)

// AT-EXEC-2 through the operator's actual card GET, hash, POST and executor.
// Concurrent claims and stale evidence are also exercised in executor and store.
func TestFoundationRestoreCardHTTP(t *testing.T) {
	fx := newCardFixture(t)
	ctx := context.Background()
	name := fx.table + "_idx"
	restore := "CREATE INDEX CONCURRENTLY " + name + " ON public." + fx.table + " USING btree (id)"
	var actionID int64
	if err := fx.pool.QueryRow(ctx, `INSERT INTO sage.action_log
        (action_type,finding_id,sql_executed,rollback_sql,outcome)
        VALUES ('drop_index',$1,$2,$3,'rollback_withheld') RETURNING id`, fx.findingID,
		"DROP INDEX CONCURRENTLY public."+name, restore).Scan(&actionID); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.pool.Exec(ctx, `UPDATE sage.findings SET status='resolved',acted_on_at=now(),
        resolved_at=now(),action_log_id=$1 WHERE id=$2`, actionID, fx.findingID); err != nil {
		t.Fatal(err)
	}
	queue := store.NewActionStore(fx.pool)
	id, err := queue.ProposeWithMetadata(ctx, nil, fx.findingID, restore, "", "safe",
		store.ActionProposalMetadata{ActionType: "restore_dropped_index",
			IdentityKey:    "restore_dropped_index:action:" + strconv.FormatInt(actionID, 10),
			PolicyDecision: "queue_for_approval"})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := queue.ListPendingByFinding(ctx, fx.findingID)
	if err != nil || len(pending) != 1 || pending[0].ID != id {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	fx.queueID = id
	path := fmt.Sprintf("/api/v1/approvals/%d/approve?database=orders", id)
	h := fx.router(t, operatorUser())
	code, body := cardCall(t, h, http.MethodPost, path,
		map[string]any{"card_hash": fx.cardHash(t)})
	code, body = approvalReceipt(t, h, fx, code, body)
	if code != 200 || body["executed"] != true || body["ok"] != true {
		t.Fatalf("approval: %d %v", code, body)
	}
	var recovered bool
	err = fx.pool.QueryRow(ctx, `SELECT outcome='rolled_back' AND
        to_regclass($2) IS NOT NULL FROM sage.action_log WHERE id=$1`, actionID,
		pgx.Identifier{"public", name}.Sanitize()).Scan(&recovered)
	if err != nil || !recovered {
		t.Fatalf("restore effect=%v err=%v", recovered, err)
	}
}

// AT-EXEC-3. The public result and durable status must distinguish a
// successful effect with a missing ledger row from an ordinary failed action.
func TestFoundationApprovalLossHTTP(t *testing.T) {
	fx := newCardFixture(t)
	ctx := context.Background()
	// Use a fixture-specific CHECK constraint so unrelated operations remain available.
	_, err := fx.pool.Exec(ctx, `ALTER TABLE sage.action_log ADD CONSTRAINT fail_fixture_ledger
        CHECK (finding_id IS DISTINCT FROM `+strconv.Itoa(fx.findingID)+`) NOT VALID`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := fx.pool.Exec(ctx, `ALTER TABLE sage.action_log
            DROP CONSTRAINT fail_fixture_ledger`); err != nil {
			t.Error(err)
		}
	})
	path := fmt.Sprintf("/api/v1/approvals/%d/approve?database=orders", fx.queueID)
	h := fx.router(t, operatorUser())
	code, body := cardCall(t, h, http.MethodPost, path,
		map[string]any{"card_hash": fx.cardHash(t)})
	code, body = approvalReceipt(t, h, fx, code, body)
	if code != 200 || body["executed"] != true || body["ok"] != false ||
		body["status"] != "executed_but_unrecorded" || body["action_log_id"] != nil {
		t.Fatalf("approval loss: %d %v", code, body)
	}
	status, _ := fx.status(t)
	if status != "executed_but_unrecorded" || fx.executions(t) != 0 {
		t.Fatalf("queue status=%q, actions=%d", status, fx.executions(t))
	}
}

func TestFoundationManualAmbiguityHTTP(t *testing.T) {
	fx := newCardFixture(t)
	_, err := fx.pool.Exec(context.Background(), `INSERT INTO sage.execution_attempt
        (database_name,finding_id,content_hash,idempotency_key,operation,inverse,pre_state)
        VALUES(current_database(),$1,'fixture',$2,$3,'','{}')`, fx.findingID,
		fmt.Sprintf("finding:%d", fx.findingID), fx.sql)
	if err != nil {
		t.Fatal(err)
	}
	request, _ := json.Marshal(map[string]any{
		"finding_id": fx.findingID, "sql": fx.sql, "database": "orders",
	})
	for _, h := range []http.HandlerFunc{
		manualExecuteHandler(fx.exec), fleetManualExecuteHandler(fx.mgr),
	} {
		w := doRequestWithUser(h, "POST", "/api/v1/actions/execute", string(request), operatorUser())
		var response map[string]any
		err := json.Unmarshal(w.Body.Bytes(), &response)
		if err != nil || w.Code != http.StatusConflict || response["status"] != "indeterminate" ||
			response["ok"] != false || response["executed"] != nil || fx.executions(t) != 0 {
			t.Fatalf("ambiguous response=%d %+v err=%v", w.Code, response, err)
		}
	}
}
