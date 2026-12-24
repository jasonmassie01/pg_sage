package changeplan

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
)

func earlierAttemptError() error {
	return fmt.Errorf("%w: %w: diagnostic only",
		executor.ErrEarlierAttemptUnresolved, executor.ErrIndeterminate)
}

// Only the typed pre-effect refusal proves the current step did no work.
// Matching text in a driver error cannot establish that fact.
func TestPlanInterruptedQueueReceipt(t *testing.T) {
	for _, tc := range []struct {
		status string
		err    error
	}{
		{"indeterminate", fmt.Errorf("%w: %s", executor.ErrIndeterminate,
			executor.ErrEarlierAttemptUnresolved)},
		{"executed_but_unrecorded", executor.ErrExecutedButUnrecorded},
		{"indeterminate", nil},
	} {
		t.Run(tc.status, func(t *testing.T) {
			f := newEngineFixture(t, "plan_stop_receipt")
			f.exec.runErr, f.exec.runLost = tc.err, tc.err == nil
			p := f.approved(chain(2, 101))
			f.tick()
			got := f.get(p.ID)
			s := got.Steps[0]
			rt := s.Runtime
			if got.Status != StatusHalted || rt.State != StateHalted ||
				!strings.HasPrefix(rt.StateReason, ReasonInterruptedUnknown+": ") ||
				strings.Contains(rt.StateReason, "This step did not run") || rt.ActionLogID != nil ||
				rt.ExecutedAt != nil || rt.Verdict != "" || rt.QueueID == nil {
				t.Fatalf("wrong interruption: %+v", rt)
			}
			q, err := f.engine.actions.GetByID(f.ctx, int(*rt.QueueID))
			if err != nil || q.Status != tc.status || q.VerificationStatus != tc.status ||
				q.AttemptCount != 1 || q.LastAttemptAt == nil || q.ActionLogID != nil ||
				!strings.Contains(q.Reason, "current attempt") {
				t.Fatalf("expected a non-actionable %s receipt: %+v %v", tc.status, q, err)
			}
			assertStopEvents(t, f.ctx, f.store, got, s, tc.status)
			assertNoQueueReplay(t, f.ctx, f.engine.actions, *q)
			f.tickWith(f.restart())
			if f.manual.callCount() != 0 || f.stepAt(p.ID, 2).Runtime.State != StatePending {
				t.Fatal("replayed an interrupted action")
			}
		})
	}
}

// A stop receipt must survive a fault after the queue has closed but before
// the plan halt event is durable. A fresh owner gets one safe way forward.
func TestPlanInterruptedHaltWriteRecovers(t *testing.T) {
	for i, cause := range []error{earlierAttemptError(), executor.ErrIndeterminate} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			f := newEngineFixture(t, "plan_stop_write")
			p := f.approved(chain(2, 101))
			f.exec.runErr = cause
			_, err := f.pool.Exec(f.ctx, `CREATE FUNCTION reject_halt() RETURNS trigger AS $$
				BEGIN RAISE EXCEPTION 'halt storage offline'; END $$ LANGUAGE plpgsql;
				CREATE TRIGGER halt_write BEFORE INSERT ON sage.plan_event
				FOR EACH ROW WHEN (NEW.kind='halted') EXECUTE FUNCTION reject_halt()`)
			if err != nil {
				t.Fatal(err)
			}
			err = f.engine.Tick(f.ctx)
			if err == nil || !strings.Contains(err.Error(), "halt storage offline") {
				t.Fatalf("lost halt-event write failure: %v", err)
			}
			status, evidence := "indeterminate", "indeterminate"
			if i == 0 {
				status, evidence = "blocked", "earlier_attempt_unresolved"
			}
			assertInterruptedReplay(t, f, p, status, evidence)
		})
	}
}

func assertInterruptedReplay(t *testing.T, f *engineFixture, p Plan, status, evidence string) {
	t.Helper()
	items := f.queueItems(p.ID)
	if len(items) != 1 || items[0].Status != status ||
		f.stepAt(p.ID, 1).Runtime.State != StateQueued {
		t.Fatalf("lost durable stop receipt or partially moved the step: %+v", items)
	}
	if _, err := f.pool.Exec(f.ctx, "DROP TRIGGER halt_write ON sage.plan_event"); err != nil {
		t.Fatal(err)
	}
	e := f.restart()
	for range 3 {
		f.tickWith(e)
	}
	got := f.get(p.ID)
	s := got.Steps[0]
	if got.Status != StatusHalted || s.Runtime.State != StateHalted ||
		!strings.HasPrefix(s.Runtime.StateReason, ReasonInterruptedUnknown) ||
		got.Steps[1].Runtime.State != StatePending || f.manual.callCount() != 0 {
		t.Fatalf("replayed or lost the halt: %s %+v", got.Status, s.Runtime)
	}
	if status == "blocked" && s.Runtime.StateReason != ReasonInterruptedUnknown+
		": "+priorRefusalText(items[0].FindingID) {
		t.Fatalf("lost earlier refusal text: %s", s.Runtime.StateReason)
	}
	assertStopEvents(t, f.ctx, f.store, got, s, evidence)
	assertNoQueueReplay(t, f.ctx, e.actions, items[0])
	if err := f.store.Resume(f.ctx, p.ID, p.PlanHash, 7); !errors.Is(err, ErrNotResumable) {
		t.Fatalf("manual resume after restart: %v", err)
	}
}

func TestPlanInterruptedCrashWithoutReceipt(t *testing.T) {
	f := newEngineFixture(t, "plan_stop_unknown")
	p := f.approved(chain(2, 101))
	f.manual.crash = func(stage string) {
		if stage == "before" {
			panic(errCrash)
		}
	}
	f.crashTick(f.engine)
	if f.stepAt(p.ID, 1).Runtime.State != StateRunning {
		t.Fatal("fixture missed the in-flight run")
	}
	f.tickWith(f.restart())
	got := f.get(p.ID)
	q := f.queueItems(p.ID)
	if got.Status != StatusHalted || len(q) != 1 || q[0].Status != "indeterminate" ||
		got.Steps[1].Runtime.State != StatePending || f.manual.callCount() != 0 {
		t.Fatalf("lost state or replayed a run with no receipt: %s %+v", got.Status, q)
	}
	assertStopEvents(t, f.ctx, f.store, got, got.Steps[0], "indeterminate")
	assertNoQueueReplay(t, f.ctx, f.engine.actions, q[0])
}

func TestPlanInterruptedRejectsObsoleteWriter(t *testing.T) {
	for _, tc := range []struct{ name, mutation string }{
		{"claim", `UPDATE sage.plan_step SET claimed_by='owner-b' WHERE state='queued'`},
		{"state", `UPDATE sage.plan_step SET state='executed' WHERE state='queued'`},
		{"binding", `UPDATE sage.action_queue SET precondition_hash='new' WHERE status='approved'`},
		{"status", `UPDATE sage.action_queue SET status='superseded' WHERE status='approved'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEngineFixture(t, "plan_stop_owner")
			p := f.approved(chain(2, 101))
			f.exec.runErr = earlierAttemptError()
			f.exec.beforeRun = func() {
				tag, err := f.pool.Exec(f.ctx, tc.mutation)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("stale writer fixture: %v", err)
				}
			}
			if err := f.engine.Tick(f.ctx); !errors.Is(err, ErrStepMoved) {
				t.Fatalf("obsolete writer result: %v", err)
			}
			items := f.queueItems(p.ID)
			status := "approved"
			if tc.name == "status" {
				status = "superseded"
			}
			if len(items) != 1 || items[0].Status != status || items[0].Reason != "" ||
				f.get(p.ID).Status != StatusRunning || countKind(f.events(p.ID), EventHalted) != 0 {
				t.Fatalf("obsolete writer changed a receipt or halted the plan: %+v", items)
			}
		})
	}
}
