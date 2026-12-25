package executor

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/store"
)

// startReplaceUndo publishes the rollback claim and the resumable step together.
// A losing compare-and-set, including one on an approved card, rolls both back.
func (e *Executor) startReplaceUndo(ctx context.Context, r *indexReplaceRecord,
	watch bool, reason string) error {
	if review := operatorReviewFrom(ctx); review != nil {
		return review.claim(ctx, func(short context.Context) error {
			return e.claimReplaceUndo(short, r, watch, reason)
		})
	}
	return e.claimReplaceUndo(ctx, r, watch, reason)
}

func (e *Executor) claimReplaceUndo(ctx context.Context, r *indexReplaceRecord,
	watch bool, reason string) error {
	if r.State != replaceCompleted && (watch ||
		(r.State != replaceOldRestored && r.State != replaceDropFailed)) {
		return errReplaceStateMoved
	}
	err := pgx.BeginTxFunc(ctx, e.pool, readCommitted, func(tx pgx.Tx) error {
		if review := operatorReviewFrom(ctx); review != nil {
			if err := review.lockPair(ctx, tx, r); err != nil {
				return err
			}
		}
		if q, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction); !watch && ok &&
			(IsDropRestoreCard(q) || IsRevertCard(q)) {
			claimed, err := store.ClaimApprovedRecoveryTx(ctx, tx, q, r.ActionLogID)
			if err != nil {
				return err
			}
			if !claimed {
				return ErrBackendApprovalRequired
			}
		} else {
			tag, err := tx.Exec(ctx, `/* pg_sage executor */ UPDATE sage.action_log
 SET outcome='rolling_back',measured_at=now(),rollback_reason=$2
 WHERE id=$1 AND action_type='replace_index' AND sql_executed=$3 AND rollback_sql=$4
   AND outcome NOT IN ('rolling_back','rolled_back')
   AND (NOT $5::boolean OR outcome IN `+monitorableOutcomes+`)`,
				r.ActionLogID, reason, r.pairSQL(), r.rollbackSQL(), watch)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errReplaceStateMoved
			}
		}
		return markReplaceUndo(ctx, tx, r)
	})
	if err != nil {
		return fmt.Errorf("claim replacement %d and its rollback: %w", r.ID, err)
	}
	r.State = replaceRollbackRecreating
	countActionOutcome(ctx, e.pool, r.ActionLogID, "rolling_back")
	return nil
}

func markReplaceUndo(ctx context.Context, tx pgx.Tx, r *indexReplaceRecord) error {
	tag, err := tx.Exec(ctx, `/* pg_sage executor */ UPDATE sage.index_replace
 SET state='rollback_recreating',updated_at=now()
 WHERE id=$1 AND action_log_id=$2 AND state=$3
   AND create_sql=$4 AND drop_sql=$5 AND rollback_sql=$6`,
		r.ID, r.ActionLogID, r.State, r.Plan.CreateSQL, r.Plan.DropSQL, r.rollbackSQL())
	if err != nil {
		return fmt.Errorf("start replacement undo: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errReplaceStateMoved
	}
	return nil
}

// Earlier versions could die after committing the claim alone. Only adopt the
// exact action and pair with no recovery already in flight. Normal resume still
// requires authorization, a table lease and the original ownership checks.
func (e *Executor) resumeClaimedReplaces(ctx context.Context) error {
	_, err := e.pool.Exec(ctx, `/* pg_sage executor */ UPDATE sage.index_replace r
 SET state='rollback_recreating',updated_at=now()
 FROM sage.action_log a
 WHERE a.id=r.action_log_id AND a.action_type='replace_index' AND a.outcome='rolling_back'
   AND r.state IN ('completed','drop_failed','old_restored')
   AND a.sql_executed=r.create_sql||E';\n'||r.drop_sql||';' AND a.rollback_sql=r.rollback_sql
   AND NOT EXISTS (SELECT FROM sage.execution_attempt x WHERE x.source_action_id=a.id
     AND x.effect_kind='recovery' AND x.state IN ('indeterminate','executed_but_unrecorded'))`)
	if err != nil {
		return fmt.Errorf("resume interrupted replacement claims: %w", err)
	}
	return nil
}

// recordReplaceUndo runs only inside the transaction that records the action.
// It cannot retire another attempt or leave a terminal replacement with an open fence.
func recordReplaceUndo(ctx context.Context, tx pgx.Tx, id int64, s specialistEffect,
	execErr error) error {
	r := s.replacement
	to, status, detail := replaceRolledBack, "recorded", ""
	if execErr != nil {
		to, status, detail = replaceRollbackFailed, "failed", execErr.Error()
	} else if s.operation == r.Plan.RecreateSQL {
		to = replaceOldRestored
	}
	if err := setTerminalReplace(ctx, tx, r, to, detail); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `/* pg_sage executor */ UPDATE sage.execution_attempt
 SET state=$5,action_id=$2,settled_at=clock_timestamp()
 WHERE id=$1 AND source_action_id=$2 AND effect_kind='recovery' AND operation=$3
   AND idempotency_key=$4 AND (state='indeterminate'
     OR (state='executed_but_unrecorded' AND $5='recorded'))`,
		id, s.source, s.operation, s.key, status)
	if err != nil {
		return fmt.Errorf("record replacement recovery attempt %d: %w", id, err)
	}
	if tag.RowsAffected() != 1 {
		return errTargetChanged
	}
	return nil
}

func setTerminalReplace(ctx context.Context, tx pgx.Tx, r *indexReplaceRecord,
	to, detail string) error {
	tag, err := tx.Exec(ctx, `/* pg_sage executor */ UPDATE sage.index_replace
 SET state=$3,verify_phase='done',updated_at=now(),error=COALESCE(NULLIF($8,''),error)
 WHERE id=$1 AND action_log_id=$2 AND state=$4
   AND create_sql=$5 AND drop_sql=$6 AND rollback_sql=$7`,
		r.ID, r.ActionLogID, to, r.State, r.Plan.CreateSQL, r.Plan.DropSQL, r.rollbackSQL(), detail)
	if err != nil {
		return fmt.Errorf("record end of replacement %d: %w", r.ID, err)
	}
	if tag.RowsAffected() != 1 {
		return errReplaceStateMoved
	}
	return nil
}

// A preflight error cannot decide an earlier dispatched attempt. Only a
// replacement with no open recovery may be marked failed by this path.
func (e *Executor) failUnstartedUndo(ctx context.Context, r *indexReplaceRecord,
	cause error) error {
	err := pgx.BeginTxFunc(ctx, e.pool, readCommitted, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `/* pg_sage executor */ UPDATE sage.action_log a
 SET outcome='rollback_failed',rollback_reason=$2,measured_at=now()
 WHERE a.id=$1 AND a.action_type='replace_index' AND a.sql_executed=$3 AND a.rollback_sql=$4
   AND a.outcome NOT IN ('rolled_back','rollback_failed')
   AND NOT EXISTS (SELECT FROM sage.execution_attempt x WHERE x.source_action_id=a.id
     AND x.state IN ('indeterminate','executed_but_unrecorded'))`,
			r.ActionLogID, "index replace rollback failed: "+cause.Error(), r.pairSQL(), r.rollbackSQL())
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("%w: inspect recovery of action %d", ErrIndeterminate, r.ActionLogID)
		}
		return setTerminalReplace(ctx, tx, r, replaceRollbackFailed, cause.Error())
	})
	if err == nil {
		countActionOutcome(ctx, e.pool, r.ActionLogID, "rollback_failed")
	}
	return err
}

// Legacy terminal rows may have committed the catalog changes but lost the
// ledger transaction. They are evidence for a read-only probe, never new DDL.
func (e *Executor) resumeTerminalUndo(ctx context.Context, r *indexReplaceRecord) error {
	var open bool
	err := e.pool.QueryRow(ctx, `/* pg_sage executor */ SELECT EXISTS (
 SELECT FROM sage.execution_attempt WHERE source_action_id=$1 AND effect_kind='recovery'
   AND state IN ('indeterminate','executed_but_unrecorded'))`, r.ActionLogID).Scan(&open)
	if err != nil {
		return fmt.Errorf("check replacement completion: %w", err)
	}
	if !open {
		r.Phase = replacePhaseDone
		return e.setReplaceFields(ctx, *r)
	}
	soft := r.State == replaceOldRestored
	s, err := e.replaceRecoveryEffect(ctx, r, soft, ActionPolicyDecision{})
	if err != nil {
		return fmt.Errorf("%w: verify completed replacement %d: %w", ErrIndeterminate, r.ID, err)
	}
	id, _, err := e.openReplaceRecovery(ctx, s)
	if err != nil {
		return err
	}
	if id == 0 {
		return fmt.Errorf("%w: no matching recovery for replacement %d", ErrIndeterminate, r.ID)
	}
	const why = "replacement undo confirmed after restart"
	if err := e.confirmReplaceUndo(ctx, s, id, soft, why); err != nil {
		return err
	}
	return e.finishUndo(ctx, r, soft, why)
}

// An acknowledged effect whose ledger write failed must never be repeated.
// Recheck both sides, including the replacement's ownership for a soft restore.
func (e *Executor) confirmReplaceUndo(ctx context.Context, s specialistEffect,
	id int64, soft bool, reason string) error {
	rec := s.replacement
	if err := e.requireOriginalDefinition(ctx, rec); err != nil {
		return fmt.Errorf("%w: verify the restored index: %w", ErrIndeterminate, err)
	}
	newOID, err := e.indexOID(ctx, rec.Plan.NewIndex)
	if err != nil {
		return fmt.Errorf("%w: verify the new index: %w", ErrIndeterminate, err)
	}
	outcome := "rolled_back"
	if soft {
		if newOID <= 0 || newOID != rec.NewOID {
			return fmt.Errorf("%w: replacement index identity changed", ErrIndeterminate)
		}
		outcome = s.before["source_outcome"].(string)
	} else if newOID != 0 {
		return fmt.Errorf("%w: replacement index still exists", ErrIndeterminate)
	}
	return e.recordRecovery(recoveryContext(ctx), id, s, outcome, reason, nil)
}
