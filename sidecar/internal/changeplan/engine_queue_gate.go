package changeplan

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/store"
)

// A stale read can race the durable queue stop. Leave that receipt untouched
// for resume, which distinguishes prior work from an uncertain current run.
func (e *Engine) movedApproval(id int) error {
	e.setNeedResume(true)
	return fmt.Errorf("%w: queue item %d changed before dispatch", ErrStepMoved, id)
}

func (e *Engine) approvalFailed(ctx context.Context, p Plan, s Step, id int, cause error) error {
	current, err := e.actions.GetByID(ctx, id)
	if err != nil {
		return errors.Join(cause, err)
	}
	if current.Status != "pending" {
		return e.movedApproval(id)
	}
	return e.failStep(ctx, p.ID, s.ID, id, "approve the queue item: "+cause.Error())
}

// Recheck the decision under the same plan lock as the queued-to-running
// transition. A stale in-memory approved item cannot restart a closed row.
func (e *Engine) beginApprovedStep(ctx context.Context, planID, stepID int64,
	q store.QueuedAction, approver int) error {
	if approver <= 0 || q.DecidedBy == nil || *q.DecidedBy != approver {
		return ErrStepMoved
	}
	return e.inTx(ctx, func(tx pgx.Tx) error {
		var hash string
		err := tx.QueryRow(ctx, `/* pg_sage */ SELECT plan_hash FROM sage.plan
			WHERE id=$1 AND status='running' FOR UPDATE`, planID).Scan(&hash)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStepMoved
		}
		if err != nil {
			return err
		}
		current, err := store.LockQueuedActionTx(ctx, tx, q.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrStepMoved
		}
		if err != nil {
			return err
		}
		if !sameApproval(current, q) || !current.ExpiresAt.After(e.cfg.Now()) {
			return ErrStepMoved
		}
		id := int64(q.ID)
		return e.transitionTx(ctx, tx, planID, hash, stepID, StateQueued, StateRunning,
			stepWrite{requireQueue: &id, requireClaim: true, requireSQL: &q.ProposedSQL, claim: true})
	})
}
