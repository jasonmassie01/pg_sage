package executor

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// exec-attempts-06: when the COMMIT reply of the record transaction is
// lost but the commit landed, the attempt is already recorded with its
// action. The record path returns that action, not indeterminate, so the
// caller goes on to finish the finding and start the verification watch.
func TestUnrecordedAfterCommittedSettlementReturnsAction(t *testing.T) {
	pool, ctx := requireDB(t)
	e := manualExecutor(pool)
	sql := fmt.Sprintf("VACUUM public.settled_%d", time.Now().UnixNano())
	before := map[string]any{}
	attempt, err := e.beginEffect(ctx, specialistEffect{kind: "policy", operation: sql,
		before: before})
	if err != nil {
		t.Fatalf("begin attempt: %v", err)
	}
	var committed int64
	if err := pool.QueryRow(ctx, `INSERT INTO sage.action_log
		(action_type, sql_executed, outcome) VALUES ('vacuum', $1, 'success')
		RETURNING id`, sql).Scan(&committed); err != nil {
		t.Fatalf("insert action: %v", err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, "DELETE FROM sage.execution_attempt WHERE id=$1", attempt)
		_, _ = pool.Exec(bg, "DELETE FROM sage.action_log WHERE sql_executed=$1", sql)
	})
	// The earlier record transaction committed; only its reply was lost.
	if _, err := pool.Exec(ctx, `UPDATE sage.execution_attempt SET state='recorded',
		action_id=$2, settled_at=clock_timestamp() WHERE id=$1`, attempt, committed); err != nil {
		t.Fatalf("settle attempt: %v", err)
	}
	id, err := e.recordWithAttempt(ctx, before, nil, nil, func(w actionLogWriter) (int64, error) {
		var id int64
		err := w.QueryRow(ctx, `INSERT INTO sage.action_log (action_type, sql_executed, outcome)
			VALUES ('vacuum', $1, 'success') RETURNING id`, sql).Scan(&id)
		return id, err
	})
	if err != nil || id != committed {
		t.Fatalf("record after a lost commit reply = %d, %v; want %d, nil", id, err, committed)
	}
	var state string
	if err := pool.QueryRow(ctx, "SELECT state FROM sage.execution_attempt WHERE id=$1",
		attempt).Scan(&state); err != nil || state != "recorded" {
		t.Fatalf("attempt state = %q, %v; want recorded", state, err)
	}
}

// An attempt that is still open after a failed record is not recorded:
// the record path stays executed_but_unrecorded.
func TestUnrecordedWithoutSettlementStaysUnrecorded(t *testing.T) {
	pool, ctx := requireDB(t)
	e := manualExecutor(pool)
	sql := fmt.Sprintf("VACUUM public.unsettled_%d", time.Now().UnixNano())
	before := map[string]any{}
	attempt, err := e.beginEffect(ctx, specialistEffect{kind: "policy", operation: sql,
		before: before})
	if err != nil {
		t.Fatalf("begin attempt: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			"DELETE FROM sage.execution_attempt WHERE id=$1", attempt)
	})
	ledgerDown := errors.New("ledger unavailable")
	id, err := e.recordWithAttempt(ctx, before, nil, nil, func(actionLogWriter) (int64, error) {
		return 0, ledgerDown
	})
	if id != 0 || !errors.Is(err, ErrExecutedButUnrecorded) {
		t.Fatalf("record with the ledger down = %d, %v; want executed_but_unrecorded", id, err)
	}
}
