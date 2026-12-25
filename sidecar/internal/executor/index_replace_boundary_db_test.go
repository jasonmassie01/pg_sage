package executor

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/store"
)

// Each fixture has a real replacement, its paired action and independent catalog objects.
// No nil executor case: the public RollbackAction validates the pool before routing here.
func replacementForUndo(t *testing.T) (*replaceFixture, indexReplaceRecord) {
	t.Helper()
	f := newReplaceFixture(t, "b")
	id, err := f.run()
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.exec.loadReplaceByAction(f.ctx, id)
	if err != nil || r.State != replaceCompleted || r.ActionLogID != id {
		t.Fatalf("setup: replacement %+v for action %d: %v", r, id, err)
	}
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(), `DELETE FROM sage.execution_attempt
 WHERE source_action_id=$1 AND effect_kind='recovery'`, id); err != nil {
			t.Error(err)
		}
	})
	return f, r
}

// The claim and entry into rollback must be indivisible for both the operator and watch.
func TestIndexReplaceClaimRollsBackOnStepConflict(t *testing.T) {
	for _, mode := range []string{"manual", "watch"} {
		t.Run(mode, func(t *testing.T) {
			f, rec := replacementForUndo(t)
			f.setState(replaceCreating)
			prior := f.action(rec.ActionLogID).outcome
			var err error
			if mode == "watch" {
				err = f.exec.undoFromWatch(f.ctx, &rec, false, replaceDecision{Reason: "slow"},
					RollbackMonitorConfig{Authorize: allowRollback})
			} else {
				err = f.exec.RollbackIndexReplace(f.ctx, rec.ActionLogID, "operator")
			}
			if err == nil || f.action(rec.ActionLogID).outcome != prior ||
				f.row().state != replaceCreating {
				t.Fatalf("conflicting claim leaked: %v, %+v", err, f.row())
			}
			if exists, _ := f.index(f.oldIndex); exists {
				t.Fatal("re-created the old index without a claim")
			}
		})
	}
}

func TestIndexReplaceConcurrentUndoClaims(t *testing.T) {
	f, rec := replacementForUndo(t)
	run := func() error {
		copy := rec
		return f.exec.startReplaceUndo(f.ctx, &copy, false, "concurrent operator")
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- run()
		}()
	}
	wg.Wait()
	close(errs)
	won := 0
	for err := range errs {
		if err == nil {
			won++
		} else if !errors.Is(err, errReplaceStateMoved) {
			t.Fatalf("unexpected rejection: %v", err)
		}
	}
	if won != 1 || f.row().state != replaceRollbackRecreating ||
		f.action(rec.ActionLogID).outcome != "rolling_back" {
		t.Fatalf("claims won=%d replacement=%+v", won, f.row())
	}
}

func TestIndexReplaceInvalidCardDoesNotClaim(t *testing.T) {
	f, rec := replacementForUndo(t)
	id := rec.ActionLogID
	prior := f.action(id).outcome
	q := store.QueuedAction{ActionType: ActionTypeRevertAction, RevertsActionID: &id}
	ctx := context.WithValue(f.ctx, approvedProposalKey{}, q)
	err := f.exec.startReplaceUndo(ctx, &rec, false, "invalid card")
	if !errors.Is(err, ErrBackendApprovalRequired) ||
		f.action(id).outcome != prior || f.row().state != replaceCompleted {
		t.Fatalf("card refusal: %v, row=%+v", err, f.row())
	}
}

func TestIndexReplaceResumesLegacyClaimBeforeFirstStep(t *testing.T) {
	f, rec := replacementForUndo(t)
	f.rollingBackWithAttempts(rec.ActionLogID)
	f.clearWatch(rec.ID)
	if err := f.restarted().ResumeIndexReplaces(f.ctx); err != nil {
		t.Fatalf("resume claim: %v", err)
	}
	f.assertRolledBack(rec.ActionLogID)
}

func (f *replaceFixture) clearWatch(id int64) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.ctx, `UPDATE sage.index_replace SET verify_phase='done'
 WHERE id=$1`, id); err != nil {
		f.t.Fatal(err)
	}
}

// Legacy versions committed rolled_back or old_restored before settling the action.
// Simulate the exact committed catalog and the matching, still-open recovery fence.
func (f *replaceFixture) openUndo(rec *indexReplaceRecord, soft bool) int64 {
	f.t.Helper()
	rec.State = replaceRollbackRecreating
	if soft {
		rec.State = replaceOldRestoring
	} else {
		f.rollingBackWithAttempts(rec.ActionLogID)
	}
	f.setState(rec.State)
	s, err := f.exec.replaceRecoveryEffect(f.ctx, rec, soft, ActionPolicyDecision{})
	if err != nil {
		f.t.Fatal(err)
	}
	token, err := f.exec.beginEffect(recoveryContext(f.ctx), s)
	if err != nil || token <= 0 {
		f.t.Fatalf("open undo: %d %v", token, err)
	}
	return token
}

func (f *replaceFixture) recoveryState(id int64) string {
	f.t.Helper()
	var state string
	err := f.pool.QueryRow(f.ctx, "SELECT state FROM sage.execution_attempt WHERE id=$1",
		id).Scan(&state)
	if err != nil {
		f.t.Fatal(err)
	}
	return state
}

func TestIndexReplaceSettlesLegacyTerminalUndo(t *testing.T) {
	for _, mode := range []string{"soft", "full"} {
		t.Run(mode, func(t *testing.T) {
			f, rec := replacementForUndo(t)
			id := rec.ActionLogID
			prior := f.action(id).outcome
			token := f.openUndo(&rec, mode == "soft")
			f.must(t, rec.Plan.RecreateSQL)
			_, original := f.indexDef(f.oldIndex)
			state, outcome := replaceOldRestored, prior
			if mode == "full" {
				f.must(t, rec.Plan.DropNewSQL)
				state, outcome = replaceRolledBack, "rolled_back"
			}
			f.setState(state)
			f.clearWatch(rec.ID)
			for range 2 {
				if err := f.restarted().ResumeIndexReplaces(f.ctx); err != nil {
					t.Fatalf("resume: %v", err)
				}
			}
			_, current := f.indexDef(f.oldIndex)
			if current != original || f.row().state != state || f.action(id).outcome != outcome ||
				f.recoveryState(token) != "recorded" {
				t.Fatalf("lost or replayed completion: row=%+v action=%+v attempt=%q",
					f.row(), f.action(id), f.recoveryState(token))
			}
			if exists, valid := f.index(f.newIndex); exists != (mode == "soft") || exists != valid {
				t.Fatalf("unexpected replacement index: exists=%v valid=%v", exists, valid)
			}
		})
	}
}

func TestIndexReplaceTerminalUndoCannotReplayDDL(t *testing.T) {
	f, rec := replacementForUndo(t)
	token := f.openUndo(&rec, false)
	f.setState(replaceRolledBack)
	f.clearWatch(rec.ID)
	// Terminal state but catalog disagrees: never infer permission to issue fresh DDL.
	err := f.restarted().ResumeIndexReplaces(f.ctx)
	if !errors.Is(err, ErrIndeterminate) || f.recoveryState(token) != "indeterminate" ||
		f.action(rec.ActionLogID).outcome != "rolling_back" {
		t.Fatalf("unconfirmed completion: %v, attempt=%s", err, f.recoveryState(token))
	}
	if exists, _ := f.index(f.oldIndex); exists {
		t.Fatal("a terminal undo replayed the CREATE")
	}
	if _, oid := f.indexDef(f.newIndex); oid != rec.NewOID {
		t.Fatalf("the new index changed from %d to %d", rec.NewOID, oid)
	}
}

// A new undo must remain resumable even after both DDLs commit. An unacknowledged
// settlement may leave executed_but_unrecorded. Recovery may prove it, never redo it.
func TestIndexReplaceRecoveryCommitsTerminalStateWithAttempt(t *testing.T) {
	f, rec := replacementForUndo(t)
	token := f.openUndo(&rec, false)
	if err := f.exec.undoSteps(f.ctx, &rec, false, ActionPolicyDecision{}); err != nil {
		t.Fatalf("execute inverse: %v", err)
	}
	if f.row().state != replaceRollbackDropping || f.recoveryState(token) != "indeterminate" {
		t.Fatalf("terminal transition preceded settlement: %+v", f.row())
	}
	_, restored := f.indexDef(f.oldIndex)
	err := f.exec.unrecorded(f.ctx, token, errors.New("cannot save settlement"))
	if !errors.Is(err, ErrExecutedButUnrecorded) {
		t.Fatalf("mark unrecorded: %v", err)
	}
	if err := f.restarted().ResumeIndexReplaces(f.ctx); err != nil {
		t.Fatalf("recover settlement: %v", err)
	}
	f.assertRolledBack(rec.ActionLogID)
	if _, oid := f.indexDef(f.oldIndex); oid != restored || f.recoveryState(token) != "recorded" {
		t.Fatalf("replayed restoration or lost settlement: %d, %s", oid, f.recoveryState(token))
	}
}

// The card check must participate in the caller's transaction. An aborted transition
// cannot consume its authorization, and a subsequent changed card must not acquire it.
func TestIndexReplaceCardClaimSharesTransaction(t *testing.T) {
	f := newRollbackGateFixture(t)
	id := insertMonitoredAction(t, f.pool, "rollback_skipped", probeRollback, "{}")
	f.e.queueRevert(f.ctx, id, probeRollback, RollbackVerdict{Reason: "test"})
	items := f.revertItems(t, id)
	if len(items) != 1 {
		t.Fatalf("pending: %+v", items)
	}
	q := store.NewActionStore(f.pool)
	card, err := q.Approve(f.ctx, items[0].ID, 1)
	if err != nil || card.Status != "approved" {
		t.Fatalf("approval: %+v %v", card, err)
	}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	won, err := store.ClaimApprovedRecoveryTx(f.ctx, tx, *card, id)
	abort := tx.Rollback(f.ctx)
	if err != nil || !won || abort != nil {
		t.Fatalf("claim=%v err=%v rollback=%v", won, err, abort)
	}
	if got, _ := actionOutcomeFor(t, f.pool, id); got != "rollback_skipped" {
		t.Fatalf("claim escaped rollback: %q", got)
	}
	stale := *card
	stale.ProposedSQL = "SELECT 1"
	if ok, err := q.ClaimApprovedRecovery(f.ctx, stale, id); ok || err != nil {
		t.Fatalf("changed proposal: claim=%v err=%v", ok, err)
	}
	if ok, err := q.ClaimApprovedRecovery(f.ctx, *card, id); !ok || err != nil {
		t.Fatalf("valid proposal: claim=%v err=%v", ok, err)
	}
	if got, _ := actionOutcomeFor(t, f.pool, id); got != "rolling_back" {
		t.Fatalf("valid claim lost: %q", got)
	}
}

// Failure to identify the original definition during preflight is not evidence
// that the already-dispatched inverse failed. Keep the fence for inspection.
func TestIndexReplaceOpenUndoWithCatalogDriftStaysFenced(t *testing.T) {
	f, rec := replacementForUndo(t)
	token := f.openUndo(&rec, false)
	err := f.exec.unrecorded(f.ctx, token, errors.New("interrupted settlement"))
	if !errors.Is(err, ErrExecutedButUnrecorded) {
		t.Fatalf("mark unrecorded: %v", err)
	}
	f.must(t, "CREATE INDEX "+f.bare+"_a ON "+f.table+" (c)")
	_, drifted := f.indexDef(f.oldIndex)
	err = f.restarted().ResumeIndexReplaces(f.ctx)
	if !errors.Is(err, ErrIndeterminate) || !errors.Is(err, ErrReplaceIdentityChanged) ||
		f.row().state != replaceRollbackRecreating ||
		f.action(rec.ActionLogID).outcome != "rolling_back" ||
		f.recoveryState(token) != "executed_but_unrecorded" {
		t.Fatalf("unverified undo lost its fence: %v, row=%+v attempt=%q",
			err, f.row(), f.recoveryState(token))
	}
	_, old := f.indexDef(f.oldIndex)
	_, newOID := f.indexDef(f.newIndex)
	if old != drifted || newOID != rec.NewOID {
		t.Fatalf("drifted indexes modified: original %d, replacement %d", old, newOID)
	}
}

// Simulate the process exiting as soon as a definite failure is recorded,
// before applyUndo can perform any cleanup. No later resume may retry it.
func TestIndexReplaceRecordsFailedStepWithAttempt(t *testing.T) {
	f, rec := replacementForUndo(t)
	token := f.openUndo(&rec, false)
	s, err := f.exec.replaceRecoveryEffect(f.ctx, &rec, false, ActionPolicyDecision{})
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("DDL refused")
	err = f.exec.runIndexRecovery(f.ctx, s, token, "operator", false, func() error {
		return cause
	})
	if !errors.Is(err, cause) || f.row().state != replaceRollbackFailed ||
		f.action(rec.ActionLogID).outcome != "rollback_failed" ||
		f.recoveryState(token) != "failed" {
		t.Fatalf("failure not recorded together: %v, row=%+v attempt=%q",
			err, f.row(), f.recoveryState(token))
	}
	if err := f.restarted().ResumeIndexReplaces(f.ctx); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if exists, _ := f.index(f.oldIndex); exists {
		t.Fatal("failed undo ran on restart")
	}
}
