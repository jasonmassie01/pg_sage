package executor

import (
	"context"
	"errors"
	"fmt"

	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/value"
)

// RollbackIndexReplace undoes a replacement: re-create the old index from
// its kept definition, then drop the new one, under the table lease. It
// is the operator's rollback of the action (RollbackAction routes here).
func (e *Executor) RollbackIndexReplace(ctx context.Context, actionID int64,
	reason string) error {
	rec, err := e.loadReplaceByAction(ctx, actionID)
	if err != nil {
		return fmt.Errorf("load the replacement of action %d: %w", actionID, err)
	}
	// Refuse before the claim what the gate would refuse now; the recorded
	// decision is the undo's own (authorizeReplaceUndo).
	if preview := e.explainReplaceUndo(ctx, rec); preview.Decision != PolicyDecisionExecute {
		return operatorRollbackRefusal(preview)
	}
	if err := e.startReplaceUndo(ctx, &rec, false, reason); err != nil {
		return fmt.Errorf("replacement of action %d cannot be rolled back from %s: %w",
			actionID, rec.State, err)
	}
	return e.applyUndo(ctx, &rec, false, nonEmpty(reason, "manual rollback"))
}

// applyUndo re-creates the old index and, unless keepNew (the soft drop's
// re-create after a verified gain), drops the new one. It runs through
// Apply under an operator-approved rollback authorization and the table
// lease; every step is idempotent, so a resumed undo continues.
func (e *Executor) applyUndo(ctx context.Context, rec *indexReplaceRecord, keepNew bool,
	reason string) error {
	_, err := e.Apply(ctx, ActionIntent{
		Authorize: func(ctx context.Context) (ActionPolicyDecision, error) {
			return e.authorizeReplaceUndo(ctx, *rec)
		},
		TargetLease: operatorLease(rec.pairSQL(), rec.ApprovedBy),
		WaitForSlot: true,
		Execute: func(ctx context.Context, decision ActionPolicyDecision) (int64, error) {
			return rec.ActionLogID, e.undoReplaceRecorded(ctx, rec, keepNew, decision, reason)
		},
	})
	var withheld *WithheldError
	if needsReconciliation(err) || errors.As(err, &withheld) {
		return err // retried by the next resume; nothing ran
	}
	if err != nil {
		return e.failUndo(ctx, rec, err)
	}
	return e.finishUndo(ctx, rec, keepNew, reason)
}

// authorizeReplaceUndo authorizes the undo as part of the operator's
// approval (the card showed it): an operator-approved rollback request.
// Emergency stop, a disabled executor and replicas still refuse it.
func (e *Executor) authorizeReplaceUndo(ctx context.Context, rec indexReplaceRecord) (
	ActionPolicyDecision, error) {
	gate := e.StandingPolicyGate()
	if gate == nil {
		return ActionPolicyDecision{}, fmt.Errorf("%s", reasonNoStandingPolicy)
	}
	decision := standingPolicyDecision(gate.Authorize(ctx, replaceUndoRequest(rec)))
	if decision.Decision != PolicyDecisionExecute {
		return decision, &WithheldError{Decision: decision}
	}
	return decision, nil
}

// explainReplaceUndo is authorizeReplaceUndo without a recorded decision.
func (e *Executor) explainReplaceUndo(
	ctx context.Context, rec indexReplaceRecord,
) ActionPolicyDecision {
	explainer, ok := e.StandingPolicyGate().(policy.Explainer)
	if !ok {
		return ActionPolicyDecision{Decision: PolicyDecisionBlocked,
			BlockedReason: reasonNoStandingPolicy}
	}
	return standingPolicyDecision(explainer.Explain(ctx, replaceUndoRequest(rec)))
}

// replaceUndoRequest is the operator-approved rollback request of an undo.
func replaceUndoRequest(rec indexReplaceRecord) policy.ActionRequest {
	req, _ := operatorRequest(rec.pairSQL(), int(rec.FindingID), rec.ApprovedBy)
	req.SQL, req.Rollback = rec.Plan.RecreateSQL, true
	req.Evidence["rolled_back_action_id"] = rec.ActionLogID
	return req
}

// undoSteps: re-create the old index when it is not valid (dropping an
// INVALID remnant of its name first), then drop the new index.
func (e *Executor) undoSteps(ctx context.Context, rec *indexReplaceRecord, keepNew bool,
	decision ActionPolicyDecision) error {
	c, err := e.replaceCatalogView(ctx, rec.Plan)
	if err != nil {
		return err
	}
	if !c.OldValid {
		if err := e.recreateOld(ctx, rec, decision); err != nil {
			return err
		}
	}
	if err := e.requireOriginalDefinition(ctx, rec); err != nil {
		return err
	}
	if keepNew {
		if rec.ActionLogID > 0 {
			return nil // recorded with the recovery attempt
		}
		return e.moveReplace(ctx, rec, replaceOldRestored, "", replaceOldRestoring)
	}
	if err := e.moveReplace(ctx, rec, replaceRollbackDropping, "", replaceRollbackRecreating,
		replaceRollbackDropping); err != nil {
		return err
	}
	if err := e.dropNewIndex(ctx, *rec); err != nil {
		return err
	}
	if rec.ActionLogID > 0 {
		return nil // keep the last step resumable until recordRecovery commits
	}
	return e.moveReplace(ctx, rec, replaceRolledBack, "", replaceRollbackDropping)
}

// recreateOld drops the INVALID remnant under the old name when it is
// provably this undo's own (its recorded OID), then re-creates the old
// index, recording the build's OID so a resume after a crash can drop it.
// While a build may still run on the remnant, the undo waits for a resume.
func (e *Executor) recreateOld(ctx context.Context, rec *indexReplaceRecord,
	decision ActionPolicyDecision) error {
	cleanup, err := e.dropBoundRemnant(ctx, rec.Plan.OldIndex, rec.OldOID, rec.Plan.Table)
	if err != nil {
		return fmt.Errorf("drop the invalid remnant of %s: %w", rec.Plan.OldIndex, err)
	}
	if cleanup.Outcome == remnantInProgress {
		return fmt.Errorf("%w: a build of %s may still be running; the undo resumes after it",
			ErrIndeterminate, rec.Plan.OldIndex)
	}
	sql := rec.Plan.RecreateSQL
	run := e.remnantRunFor(sql, e.lockOption(sql, decision))
	run.onCapture = func(oid int64) { e.recordUndoBuildOID(ctx, rec.ID, oid) }
	if _, err := run.exec(ctx, sql); err != nil {
		return fmt.Errorf("re-create %s: %w", rec.Plan.OldIndex, err)
	}
	return nil
}

// dropNewIndex drops the new index when it is the one this replacement
// built (its recorded OID); an INVALID one is a remnant of the build.
func (e *Executor) dropNewIndex(ctx context.Context, rec indexReplaceRecord) error {
	oid, err := e.indexOID(ctx, rec.Plan.NewIndex)
	if err != nil || oid == 0 {
		return err
	}
	if rec.NewOID <= 0 || oid != rec.NewOID {
		return fmt.Errorf("%w: %s is OID %d, built as %d; it is kept",
			ErrReplaceIdentityChanged, rec.Plan.NewIndex, oid, rec.NewOID)
	}
	sql := rec.Plan.DropNewSQL
	return ExecConcurrently(ctx, e.actionDB(), sql, e.ddlTimeout(),
		WithLockTimeout(e.lockTimeoutMS(sql, ActionPolicyDecision{})))
}

func (e *Executor) failUndo(ctx context.Context, rec *indexReplaceRecord, cause error) error {
	var err error
	if rec.ActionLogID <= 0 {
		err = e.moveReplace(ctx, rec, replaceRollbackFailed, cause.Error(),
			replaceRollbackRecreating, replaceRollbackDropping, replaceOldRestoring)
	} else if rec.State != replaceRollbackFailed {
		err = e.failUnstartedUndo(ctx, rec, cause)
	}
	return errors.Join(fmt.Errorf("undo the replacement: %w", cause), err)
}

// finishUndo records the undone replacement on its action and ends its
// verification.
func (e *Executor) finishUndo(ctx context.Context, rec *indexReplaceRecord, keepNew bool,
	reason string) error {
	rec.Phase = replacePhaseDone
	if rec.ActionLogID <= 0 {
		return e.setReplaceFields(ctx, *rec)
	}
	if keepNew {
		rec.State = replaceOldRestored
		e.notifyPostDDL(ctx, rec.Plan.RecreateSQL)
		return nil
	}
	rec.State = replaceRolledBack
	_, err := finalizeActionVerification(ctx, e.pool, rec.ActionLogID, "revert", reason)
	if _, zerr := value.NewPostgresRepository(e.pool).ZeroCreditOnRevert(ctx,
		rec.ActionLogID, "rolled_back"); zerr != nil {
		e.logFn("executor", "zero credit of rolled back action %d: %v", rec.ActionLogID, zerr)
	}
	e.notifyPostDDL(ctx, rec.Plan.RecreateSQL)
	return err
}

// replaceUndoAuthorizer is the replace watch's yes/no check before an
// automatic undo: the gate's answer for the undo now. The undo's run
// records its own decision (authorizeReplaceUndo).
func (e *Executor) replaceUndoAuthorizer(actionID int64) func(context.Context, string) bool {
	return func(ctx context.Context, _ string) bool {
		rec, err := e.loadReplaceByAction(ctx, actionID)
		if err != nil {
			e.logFn("executor", "replacement of action %d: %v", actionID, err)
			return false
		}
		return e.explainReplaceUndo(ctx, rec).Decision == PolicyDecisionExecute
	}
}
