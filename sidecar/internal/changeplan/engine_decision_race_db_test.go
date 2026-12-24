package changeplan

import (
	"context"
	"errors"
	"testing"
)

func TestPlanRunnerRequiresApprovedDecision(t *testing.T) {
	f := newEngineFixture(t, "plan_runner_approval")
	p := f.approved(chain(2, 101))
	s, q := f.queuedStep(p)
	f.exec1("UPDATE sage.plan SET status='running' WHERE id=$1 AND status='approved'", p.ID)
	ctx := context.WithValue(f.ctx, engineRunKey{},
		engineRun{plan: p.ID, step: s.ID, owner: f.engine.cfg.Owner})
	runner := f.engine.Runner(f.manual)
	if _, err := runner.RunApproved(ctx, q, 7); !errors.Is(err, ErrNotEngineRun) ||
		f.manual.callCount() != 0 || f.stepState(p) != StateQueued {
		t.Fatalf("a pending queue row admitted the runner: %v", err)
	}
	item, err := f.engine.actions.Approve(f.ctx, q.ID, 7)
	if err != nil || item.Status != "approved" {
		t.Fatalf("approve the pending fixture: %v", err)
	}
	if _, err := runner.RunApproved(ctx, *item, 8); !errors.Is(err, ErrNotEngineRun) ||
		f.manual.callCount() != 0 || f.stepState(p) != StateQueued {
		t.Fatalf("a different actor reused this approval: %v", err)
	}
}

// Deliver the terminal queue receipt at each point where an old pending or
// approved read could still be in memory. No pending read authorizes a replay.
func TestPlanRunnerRefusesStaleQueueRead(t *testing.T) {
	for _, stage := range []string{"pending", "approved", "handoff"} {
		t.Run(stage, func(t *testing.T) {
			f := newEngineFixture(t, "plan_stale_read")
			p := f.approved(chain(2, 101))
			why := priorRefusalText(int(*p.Steps[0].FindingID))
			stop := func() {
				f.exec1(`UPDATE sage.action_queue SET status='blocked',reason=$1
					WHERE status='approved'`, why)
			}
			var err error
			if stage == "handoff" {
				f.exec.beforeRun = stop
				err = f.engine.Tick(f.ctx)
			} else {
				f.exec.beforeRun = func() { panic(errCrash) }
				f.crashTick(f.engine)
				f.exec.beforeRun = nil
				stop()
				s := f.stepAt(p.ID, 1)
				err = f.engine.runQueued(f.ctx, p, s, int(*s.Runtime.QueueID), 7, stage == "pending")
			}
			q := f.queueItems(p.ID)
			if !errors.Is(err, ErrStepMoved) || f.manual.callCount() != 0 ||
				f.stepState(p) != StateQueued || len(q) != 1 || q[0].Status != "blocked" ||
				q[0].Reason != why || q[0].AttemptCount != 0 {
				t.Fatalf("stale read changed the terminal receipt: state=%s runs=%d error=%v",
					f.stepState(p), f.manual.callCount(), err)
			}
			f.exec.beforeRun = nil
			f.tick()
			got := f.get(p.ID)
			if got.Status != StatusHalted || got.Steps[1].Runtime.State != StatePending ||
				got.Steps[0].Runtime.StateReason != ReasonInterruptedUnknown+": "+why ||
				f.manual.callCount() != 0 || f.ledgerRuns(p.Steps[0].ProposedSQL) != 0 {
				t.Fatalf("stale approval advanced the plan: %+v", got.Steps[0].Runtime)
			}
			assertStopEvents(t, f.ctx, f.store, got, got.Steps[0], "earlier_attempt_unresolved")
		})
	}
}
