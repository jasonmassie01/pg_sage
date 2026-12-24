package changeplan

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/executor"
)

func TestPlanInterruptedPlanMoved(t *testing.T) {
	for _, status := range []Status{StatusApproved, StatusCancelled} {
		t.Run(string(status), func(t *testing.T) {
			f := newEngineFixture(t, "plan_stop_moved")
			p := f.approved(chain(2, 101))
			f.exec.runErr = earlierAttemptError()
			f.exec.beforeRun = func() {
				tag, err := f.pool.Exec(f.ctx,
					"UPDATE sage.plan SET status=$2 WHERE id=$1 AND status='running'", p.ID, status)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("fixture did not move the plan: %v", err)
				}
			}
			err := f.engine.Tick(f.ctx)
			items := f.queueItems(p.ID)
			if !errors.Is(err, ErrStepMoved) || f.get(p.ID).Status != status ||
				len(items) != 1 || items[0].Status != "approved" || items[0].Reason != "" ||
				countKind(f.events(p.ID), EventHalted) != 0 {
				t.Fatalf("stale receipt changed a moved plan or another item: %v", err)
			}
		})
	}
}

// Hold a replacement decision uncommitted until the retiring writer is
// waiting on its lock. Reading an earlier approval without locking it is unsafe.
func TestPlanInterruptedConcurrentDecisionMovement(t *testing.T) {
	f := newEngineFixture(t, "plan_stop_race")
	p := f.approved(chain(2, 101))
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	locked := make(chan error, 1)
	f.exec.runErr = executor.ErrIndeterminate
	f.exec.beforeRun = func() {
		var id int
		locked <- tx.QueryRow(ctx, `UPDATE sage.action_queue SET decided_by=8
			WHERE status='approved' AND decided_by=7 RETURNING id`).Scan(&id)
	}
	done := make(chan error, 1)
	go func() { done <- f.engine.Tick(ctx) }()
	select {
	case err := <-locked:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-done:
		t.Fatalf("step did not reach the conflicting approval: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waitForPlanReceiptLock(t, f, ctx, int(tx.Conn().PgConn().PID()))
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrStepMoved) {
		t.Fatalf("the stale writer did not refuse the competing decision: %v", err)
	}
	items := f.queueItems(p.ID)
	if len(items) != 1 || items[0].Status != "approved" || items[0].DecidedBy == nil ||
		*items[0].DecidedBy != 8 || items[0].AttemptCount != 0 || items[0].Reason != "" ||
		f.get(p.ID).Status != StatusRunning || f.manual.callCount() != 0 {
		t.Fatal("the competing approval was overwritten")
	}
}

func waitForPlanReceiptLock(t *testing.T, f *engineFixture, ctx context.Context, pid int) {
	t.Helper()
	for {
		var waiting bool
		err := f.pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT FROM pg_stat_activity WHERE datname=current_database()
			AND $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting)
		if err != nil {
			t.Fatalf("observe the blocked writer: %v", err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// An unrelated ledger entry might appear after the receipt. Even an exact
// SQL and finding match must not turn a pre-execution refusal into success.
func TestPlanInterruptedRunningReceiptWinsOverLateLedger(t *testing.T) {
	f := newEngineFixture(t, "plan_stop_late")
	p := f.approved(chain(2, 101))
	f.manual.crash = func(stage string) {
		if stage == "before" {
			panic(errCrash)
		}
	}
	f.crashTick(f.engine)
	s := f.stepAt(p.ID, 1)
	if s.Runtime.State != StateRunning || s.Runtime.QueueID == nil {
		t.Fatalf("fixture missed the running state: %+v", s.Runtime)
	}
	why := priorRefusalText(int(*s.FindingID))
	tag, err := f.pool.Exec(f.ctx, `UPDATE sage.action_queue SET status='blocked',
		reason=$2 WHERE id=$1 AND status='approved'`, *s.Runtime.QueueID, why)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the stop: %v", err)
	}
	_, err = f.pool.Exec(f.ctx, `INSERT INTO sage.action_log
		(action_type, finding_id, sql_executed, outcome, executed_at)
		VALUES ('create_index', $1, $2, 'monitoring', now())`, s.FindingID, s.ProposedSQL)
	if err != nil {
		t.Fatal(err)
	}
	f.tickWith(f.restart())
	got := f.get(p.ID)
	rt := got.Steps[0].Runtime
	if got.Status != StatusHalted || rt.ActionLogID != nil || rt.State != StateHalted ||
		rt.StateReason != ReasonInterruptedUnknown+": "+why || f.manual.callCount() != 0 ||
		got.Steps[1].Runtime.State != StatePending || f.ledgerRuns(s.ProposedSQL) != 1 {
		t.Fatalf("resume attributed a later action to a refused step: %+v", rt)
	}
	assertStopEvents(t, f.ctx, f.store, got, got.Steps[0], "earlier_attempt_unresolved")
}
