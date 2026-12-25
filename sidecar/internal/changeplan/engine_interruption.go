package changeplan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/store"
)

// The plan must stop in all three cases. Only the typed refusal establishes
// that it was a different attempt whose effects are unknown.
type runStop struct {
	status, verification, reason string
}

func stopReceipt(status string, finding int) runStop {
	switch status {
	case "blocked":
		why := fmt.Sprintf("This step did not run. Reconcile the earlier attempt for finding %d, "+
			"then cancel this plan.", finding)
		return runStop{status, "not_started", why}
	case "executed_but_unrecorded":
		return runStop{status, status, "This step ran without a recorded result. " +
			"Reconcile the current attempt, then cancel this plan."}
	default:
		return runStop{"indeterminate", "indeterminate", "This step may have run. " +
			"Reconcile the current attempt, then cancel this plan."}
	}
}

func (r runStop) detail() map[string]any {
	if r.status == "blocked" {
		return map[string]any{"execution_status": "earlier_attempt_unresolved", "executed": false}
	}
	return map[string]any{"execution_status": r.status}
}

func (e *Engine) stopRun(ctx context.Context, p Plan, s Step,
	q store.QueuedAction, cause error) error {
	status := executor.RunUncertainty(cause)
	if errors.Is(cause, executor.ErrEarlierAttemptUnresolved) {
		status = "blocked"
	}
	r := stopReceipt(status, q.FindingID)
	why := r.reason
	if cause == nil {
		why += " The executor reported success with no action log ID."
	} else if status != "blocked" {
		why += " " + cause.Error()
	}
	// Finish only the receipt after cancellation, never another execution.
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return e.recordStop(write, p, s, q, r, why)
}

// Retire only this approval under its live step claim. Commit the queue
// receipt first. If writing the halt fails, a fresh owner reads this terminal
// status instead of replaying a queued approval. No execution attempt is edited.
func (e *Engine) recordStop(ctx context.Context, p Plan, s Step, q store.QueuedAction,
	r runStop, why string) error {
	var state string
	err := e.inTx(ctx, func(tx pgx.Tx) error {
		var until *time.Time
		if err := tx.QueryRow(ctx, lockStopStep, p.ID, s.ID, p.PlanHash, q.ID,
			e.cfg.Owner, q.FindingID, q.ProposedSQL).Scan(&state, &until); err != nil {
			return err
		}
		current, err := store.LockQueuedActionTx(ctx, tx, q.ID)
		if err != nil {
			return err
		}
		if !sameApproval(current, q) || until == nil || !until.After(e.cfg.Now()) {
			return ErrStepMoved
		}
		return r.retire(ctx, tx, q.ID)
	})
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, ErrStepMoved) {
		return fmt.Errorf("%w: interrupted plan %d step %d no longer owns item %d",
			ErrStepMoved, p.ID, s.Ordinal, q.ID)
	}
	if err != nil {
		e.setNeedResume(true)
		return fmt.Errorf("record interrupted plan item %d: %w", q.ID, err)
	}
	id := int64(q.ID)
	s.Runtime.QueueID, s.Runtime.State = &id, StepState(state)
	err = e.haltInterrupted(ctx, p, s, why, r.detail())
	if err != nil {
		e.setNeedResume(true)
	}
	return err
}

const lockStopStep = `/* pg_sage */ SELECT s.state, s.claimed_until
	FROM sage.plan p JOIN sage.plan_step s ON s.plan_id=p.id
	WHERE p.id=$1 AND s.id=$2 AND p.plan_hash=$3 AND p.status='running'
	  AND s.queue_id=$4 AND s.claimed_by=$5 AND s.state IN ('queued','running')
	  AND s.action_log_id IS NULL AND s.executed_at IS NULL
	  AND (s.finding_id IS NULL OR s.finding_id=$6) AND s.proposed_sql=$7
	FOR UPDATE OF p,s`

func sameApproval(a, expected store.QueuedAction) bool {
	return expected.Status == "approved" && a.Status == expected.Status &&
		a.DecidedBy != nil && expected.DecidedBy != nil && *a.DecidedBy == *expected.DecidedBy &&
		a.DecidedAt != nil && expected.DecidedAt != nil && a.DecidedAt.Equal(*expected.DecidedAt) &&
		a.ActionLogID == nil && a.VerificationStatus == expected.VerificationStatus &&
		a.ProposalRef() == expected.ProposalRef()
}

func (r runStop) retire(ctx context.Context, tx pgx.Tx, id int) error {
	tag, err := tx.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
		SET status=$2, verification_status=$3, reason=$4, cooldown_until=NULL,
		    attempt_count=attempt_count+CASE WHEN $2='blocked' THEN 0 ELSE 1 END,
		    last_attempt_at=CASE WHEN $2='blocked' THEN last_attempt_at ELSE now() END
		WHERE id=$1 AND status='approved' AND action_log_id IS NULL`,
		id, r.status, r.verification, r.reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrStepMoved
	}
	return nil
}

// A missing or contradictory binding cannot establish a pre-execution refusal.
// The ordinary unknown halt preserves the plan and leaves other items alone.
func (e *Engine) resumeInterruption(ctx context.Context, p Plan, s Step,
	ev resumeEvidence, why string) error {
	rt := s.Runtime
	if (rt.State != StateQueued && rt.State != StateRunning) || rt.ActionLogID != nil ||
		rt.QueueID == nil || *rt.QueueID != ev.queueID || ev.queueItems != 1 ||
		ev.startFinding <= 0 || !ev.floorKnown {
		return e.haltUnknown(ctx, p, s, why)
	}
	q, err := e.actions.GetByID(ctx, int(ev.queueID))
	if err != nil {
		return err
	}
	if q.Status != ev.queueStatus {
		return ErrStepMoved
	}
	if q.IdentityKey != PlanStepKey(p.ID, s.ID) || q.ActionLogID != nil ||
		q.FindingID != int(ev.startFinding) || q.ActionType != s.ActionType ||
		(p.DatabaseID == nil) != (q.DatabaseID == nil) ||
		(p.DatabaseID != nil && *p.DatabaseID != *q.DatabaseID) ||
		q.ProposedSQL != s.ProposedSQL || q.RollbackSQL != s.RollbackSQL ||
		q.DecidedBy == nil || *q.DecidedBy <= 0 || q.DecidedAt == nil {
		return e.haltUnknown(ctx, p, s, why)
	}
	r := stopReceipt(q.Status, q.FindingID)
	if q.Status == "approved" {
		return e.recordStop(ctx, p, s, *q, r, why)
	}
	if r.status != q.Status || r.verification != q.VerificationStatus || r.reason != q.Reason {
		return e.haltUnknown(ctx, p, s, why)
	}
	return e.haltInterrupted(ctx, p, s, r.reason, r.detail())
}
