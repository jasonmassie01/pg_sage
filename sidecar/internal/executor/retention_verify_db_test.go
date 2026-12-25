package executor

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/policy"
)

// exec-attempts-05: verification runs only after the batch committed. Its
// attempt is recorded (the rows are gone) whatever verification finds; a
// verification read that fails leaves the batch unverifiable, not failed.

type retentionReceipt struct {
	outcome, verdict, attempt string
	attemptAction, deleted    int64
	runID                     int64
}

func readRetentionReceipt(t *testing.T, pool *pgxpool.Pool, actionID int64) retentionReceipt {
	t.Helper()
	var r retentionReceipt
	err := pool.QueryRow(context.Background(), `SELECT al.outcome,
		COALESCE((SELECT verdict FROM sage.verification WHERE action_log_id=al.id), ''),
		a.state, COALESCE(a.action_id, 0),
		COALESCE((al.after_state->>'deleted_rows')::bigint, -1),
		COALESCE((al.after_state->>'retention_run_id')::bigint, -1)
		FROM sage.action_log al JOIN sage.execution_attempt a
		  ON a.source_action_id=al.id AND a.effect_kind='retention'
		WHERE al.id=$1`, actionID).Scan(&r.outcome, &r.verdict, &r.attempt,
		&r.attemptAction, &r.deleted, &r.runID)
	if err != nil {
		t.Fatalf("read retention receipt of action %d: %v", actionID, err)
	}
	return r
}

func TestRetentionVerifyReadErrorKeepsCommittedBatchRecorded(t *testing.T) {
	pool, ctx := requireDB(t)
	table := retentionTable(t, pool)
	exec := retentionExecutor(pool, policy.SerializePark)
	stub := &retentionStub{pool: pool, table: table, reported: 4, recorded: 4}
	req := retentionRequest(table, stub)
	restore := func() {
		_, _ = pool.Exec(context.Background(),
			"ALTER TABLE IF EXISTS sage.retention_run_hidden RENAME TO retention_run")
	}
	t.Cleanup(restore)
	var runID int64
	req.Delete = func(ctx context.Context, run RetentionExecution) (RetentionOutcome, error) {
		out, err := stub.delete(ctx, run)
		runID = out.RunID
		if err == nil {
			// The batch has committed; its durable record becomes unreadable.
			_, err = pool.Exec(ctx, "ALTER TABLE sage.retention_run RENAME TO retention_run_hidden")
		}
		return out, err
	}

	actionID, err := exec.ExecuteRetention(ctx, req)
	restore()

	if err != nil || actionID <= 0 {
		t.Fatalf("ExecuteRetention = %d, %v; a committed batch is not a failure", actionID, err)
	}
	r := readRetentionReceipt(t, pool, actionID)
	if r.outcome != "success" || r.verdict != "unverifiable" {
		t.Fatalf("receipt %+v, want success with an unverifiable verification", r)
	}
	if r.attempt != "recorded" || r.attemptAction != actionID || r.deleted != 4 ||
		r.runID != runID {
		t.Fatalf("receipt %+v, want the attempt recorded with 4 rows of run %d", r, runID)
	}
}

func TestRetentionVerifyViolationKeepsCommittedAttemptRecorded(t *testing.T) {
	pool, ctx := requireDB(t)
	table := retentionTable(t, pool)
	exec := retentionExecutor(pool, policy.SerializePark)
	stub := &retentionStub{pool: pool, table: table, reported: 3, recorded: 3, outside: 1}

	actionID, err := exec.ExecuteRetention(ctx, retentionRequest(table, stub))

	if !errors.Is(err, ErrRetentionUnverified) {
		t.Fatalf("ExecuteRetention = %v, want ErrRetentionUnverified", err)
	}
	r := readRetentionReceipt(t, pool, actionID)
	if r.outcome != "failed" || r.verdict != "unverifiable" {
		t.Fatalf("receipt %+v, want failed/unverifiable", r)
	}
	if r.attempt != "recorded" || r.attemptAction != actionID || r.deleted != 3 {
		t.Fatalf("receipt %+v, want the committed batch's attempt recorded with 3 rows", r)
	}
}

// exec-attempts-03: while a batch's attempt is unresolved, a retry is
// refused before it records anything: no failed "batch not started"
// action per cycle.
func TestRetentionOpenAttemptDoesNotAppendFailedActions(t *testing.T) {
	pool, ctx := requireDB(t)
	table := retentionTable(t, pool)
	exec := retentionExecutor(pool, policy.SerializePark)
	req := retentionRequest(table, &retentionStub{pool: pool, table: table})
	req.Delete = func(context.Context, RetentionExecution) (RetentionOutcome, error) {
		return RetentionOutcome{}, context.DeadlineExceeded
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM sage.execution_attempt
			WHERE effect_kind='retention' AND idempotency_key=$1`,
			"retention:public."+table+":created_at")
	})
	if _, err := exec.ExecuteRetention(ctx, req); !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("ambiguous batch = %v, want indeterminate", err)
	}
	before := len(retentionActions(t, pool, table))
	for range 2 {
		if _, err := exec.ExecuteRetention(ctx, req); !errors.Is(err, ErrIndeterminate) {
			t.Fatalf("retry over an open attempt = %v, want indeterminate", err)
		}
	}
	if after := retentionActions(t, pool, table); len(after) != before {
		t.Fatalf("retries appended actions: %d before, %v after", before, after)
	}
}
