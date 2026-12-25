package executor

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func reviewedExecution(t *testing.T, pool *pgxpool.Pool, id int64) RollbackReview {
	t.Helper()
	var r RollbackReview
	err := pool.QueryRow(t.Context(),
		`SELECT id,executed_at,action_type,finding_id,sql_executed,rollback_sql,
		        outcome,COALESCE(rollback_reason,'') FROM sage.action_log WHERE id=$1`, id).
		Scan(&r.ID, &r.At, &r.Kind, &r.Finding, &r.SQL, &r.Reverse, &r.Outcome, &r.Reason)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func reviewedIndex(t *testing.T) (rollbackGateFixture, RollbackReview) {
	t.Helper()
	f := newRollbackGateFixture(t)
	create := "CREATE INDEX oncall_undo_idx ON public.oncall_undo (a)"
	mustExec(t, f.pool, f.ctx, "CREATE TABLE public.oncall_undo (a int)")
	mustExec(t, f.pool, f.ctx, create)
	id := f.insertExecutedAction(t, create,
		"DROP INDEX CONCURRENTLY IF EXISTS public.oncall_undo_idx")
	return f, reviewedExecution(t, f.pool, id)
}

func assertReviewedClaim(t *testing.T, f rollbackGateFixture, id int64, state string, kept bool) {
	t.Helper()
	var present bool
	var got string
	err := f.pool.QueryRow(f.ctx,
		`SELECT to_regclass('public.oncall_undo_idx') IS NOT NULL, outcome
		 FROM sage.action_log WHERE id=$1`, id).Scan(&present, &got)
	if err != nil || kept != present || state != got {
		t.Fatalf("index present %v, outcome %s, want %v and %s (%v)", present, got, kept, state, err)
	}
}

func TestReviewedRollbackMutationAtClaim(t *testing.T) {
	changes := map[string]string{
		"SQL":     `UPDATE sage.action_log SET sql_executed='SELECT 2' WHERE id=$1`,
		"undo":    `UPDATE sage.action_log SET rollback_sql='SELECT 3' WHERE id=$1`,
		"time":    `UPDATE sage.action_log SET executed_at=executed_at+interval '1us' WHERE id=$1`,
		"kind":    `UPDATE sage.action_log SET action_type='manual' WHERE id=$1`,
		"outcome": `UPDATE sage.action_log SET outcome='monitoring' WHERE id=$1`,
		"reason":  `UPDATE sage.action_log SET rollback_reason='review' WHERE id=$1`,
	}
	for name, sql := range changes {
		t.Run(name, func(t *testing.T) {
			f, r := reviewedIndex(t)
			calls := 0
			gate := func(ctx context.Context, claim func() error) error {
				calls++
				if _, err := f.pool.Exec(ctx, sql, r.ID); err != nil {
					t.Fatal(err)
				}
				return claim()
			}
			err := f.e.RollbackReviewed(f.ctx, r, "writes slowed", gate)
			if !errors.Is(err, ErrRollbackChanged) || calls != 1 {
				t.Fatalf("claim rechecked %d times, error %v", calls, err)
			}
			if name == "outcome" {
				r.Outcome = "monitoring"
			}
			assertReviewedClaim(t, f, r.ID, r.Outcome, true)
		})
	}
}

func TestReviewedRollbackGateAndIdentity(t *testing.T) {
	f, r := reviewedIndex(t)
	blocked := errors.New("changed registration")
	deny := func(context.Context, func() error) error { return blocked }
	for _, invalid := range []RollbackReview{{}, {ID: r.ID}, {ID: -1}, {ID: r.ID, At: r.At}} {
		err := f.e.RollbackReviewed(f.ctx, invalid, "reviewed", deny)
		if !errors.Is(err, ErrRollbackChanged) {
			t.Errorf("invalid proof reached gate: %v", err)
		}
	}
	if err := f.e.RollbackReviewed(f.ctx, r, "operator", nil); !errors.Is(err, ErrRollbackChanged) {
		t.Fatalf("nil gate error %v", err)
	}
	if err := f.e.RollbackReviewed(f.ctx, r, "operator", deny); !errors.Is(err, blocked) {
		t.Fatalf("reservation error lost: %v", err)
	}
	assertReviewedClaim(t, f, r.ID, "success", true)
}

func TestReviewedRollbackOnlyOneOperatorWins(t *testing.T) {
	f, r := reviewedIndex(t)
	gate := func(_ context.Context, claim func() error) error { return claim() }
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- f.e.RollbackReviewed(f.ctx, r, "reviewed", gate)
		}()
	}
	wg.Wait()
	close(errs)
	won := 0
	for err := range errs {
		if err == nil {
			won++
		}
	}
	if won != 1 {
		t.Fatalf("successful operators %d, want one", won)
	}
	assertReviewedClaim(t, f, r.ID, "rolled_back", false)
}

func TestReviewedRollbackRejectsLateReplacementDrift(t *testing.T) {
	f, rec := replacementForUndo(t)
	r := reviewedExecution(t, f.pool, rec.ActionLogID)
	gate := func(ctx context.Context, claim func() error) error {
		_, err := f.pool.Exec(ctx,
			`UPDATE sage.action_log SET executed_at=executed_at+interval '1us' WHERE id=$1`, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		return claim()
	}
	err := f.exec.RollbackReviewed(f.ctx, r, "reviewed", gate)
	if !errors.Is(err, ErrRollbackChanged) || f.row().state != replaceCompleted ||
		f.action(r.ID).outcome != r.Outcome {
		t.Fatalf("state %s, outcome %s, err %v", f.row().state, f.action(r.ID).outcome, err)
	}
}

func TestReviewedRollbackCanUndoReplacement(t *testing.T) {
	f, rec := replacementForUndo(t)
	r := reviewedExecution(t, f.pool, rec.ActionLogID)
	gate := func(_ context.Context, claim func() error) error { return claim() }
	err := f.exec.RollbackReviewed(f.ctx, r, "reviewed", gate)
	if err != nil || f.action(r.ID).outcome != "rolled_back" || f.row().state == replaceCompleted {
		t.Fatalf("state %s, outcome %s, err %v", f.row().state, f.action(r.ID).outcome, err)
	}
}
