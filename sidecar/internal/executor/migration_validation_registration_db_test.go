package executor

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/store"
)

func (f pendingValidation) replacement(t *testing.T, alias string) *Executor {
	t.Helper()
	e := concExecutor(t, f.e.pool, 3000)
	e.cfg.CloudEnvironment = "postgres"
	e.WithDatabaseName(alias)
	e.WithActionStore(f.q, "approval")
	return e
}

func TestMigrationValidationApprovalCannotMoveBetweenRegistrations(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
	a := f.approve(t, f.propose(t))
	for _, name := range []string{"rehearsal", f.e.databaseName} {
		other := f.replacement(t, name)
		result, err := other.RunApprovedAction(f.ctx, a, 8)
		var untouched bool
		read := f.e.pool.QueryRow(f.ctx, `SELECT NOT EXISTS (
			SELECT FROM sage.execution_attempt WHERE finding_id=$1)`, a.FindingID).Scan(&untouched)
		if err == nil || result.ActionLogID != 0 || read != nil || !untouched {
			t.Fatalf("other executor=%+v err=%v untouched=%t read=%v", result, err, untouched, read)
		}
		f.assertRows(t, false, false)
	}
	run, err := f.e.RunApprovedAction(f.ctx, a, 8)
	if err != nil || run.VerificationStatus != "verified" {
		t.Fatalf("original run=%+v err=%v", run, err)
	}
	f.assertRows(t, true, false)
	var bound bool
	err = f.e.pool.QueryRow(f.ctx, `SELECT COALESCE(
		f.detail->'validation_registration'->>'database'=$2
		AND f.detail->'validation_registration'->>'key'<>''
		AND f.detail->'validation_registration'=x.pre_state->'validation_registration'
		AND f.detail->'validation_registration'=x.pre_state->'validation_commit'->'registration',
		false) FROM sage.findings f JOIN sage.execution_attempt x ON x.finding_id=f.id
		WHERE f.id=$1`, a.FindingID, f.e.databaseName).Scan(&bound)
	if err != nil || !bound {
		t.Fatalf("registration missing from approval, attempt or proof: %t %v", bound, err)
	}
}

func TestMigrationValidationRestartRequiresFreshQuestion(t *testing.T) {
	for _, status := range []string{"pending", "scheduled"} {
		t.Run(status, func(t *testing.T) {
			f := newPendingValidation(t)
			if f.digest == "" {
				return
			}
			old := f.propose(t)
			if status == "scheduled" {
				ctx := store.WithExpectedProposal(f.ctx, old.ProposalRef())
				_, err := f.q.Schedule(ctx, old.ID, 8, old.ProposedSQL,
					time.Now().Add(-time.Minute), nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			fresh := f.replacement(t, f.e.databaseName)
			if n := fresh.RunScheduledApprovals(f.ctx); n != 0 {
				t.Fatalf("replacement ran %d approvals before a new review", n)
			}
			id, err := fresh.ProposeValidation(f.ctx, requestedValidation, f.digest, 7)
			var once bool
			read := f.e.pool.QueryRow(f.ctx, `SELECT
				(SELECT status IN ('superseded','expired') FROM sage.action_queue WHERE id=$1)
				AND (SELECT status='pending' AND decided_by IS NULL
					FROM sage.action_queue WHERE id=$2)
				AND NOT EXISTS (SELECT FROM sage.execution_attempt)`, old.ID, id).Scan(&once)
			if err != nil || id <= 0 || id == old.ID || read != nil || !once {
				t.Fatalf("old=%d new=%d err=%v fresh=%t read=%v", old.ID, id, err, once, read)
			}
			f.assertRows(t, false, true)
		})
	}
}

// A reply can be lost after COMMIT. Capture the expected settlement, then present
// a history where the same numeric attempt has a different worker's evidence.
func TestMigrationValidationReceiptDoesNotFollowReusedAttemptNumber(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
	a := f.approve(t, f.propose(t))
	result, err := f.e.RunApprovedAction(f.ctx, a, 8)
	if err != nil || result.ActionLogID <= 0 {
		t.Fatalf("run=%+v err=%v", result, err)
	}
	var raw []byte
	w := &validationWitness{database: f.e.databaseName}
	err = f.e.pool.QueryRow(f.ctx, `SELECT pre_state-'validation_commit',
		pre_state->'validation_commit' FROM sage.execution_attempt WHERE action_id=$1`,
		result.ActionLogID).Scan(&w.pre, &raw)
	if err != nil || json.Unmarshal(raw, w) != nil || w.Queue != a.ID || w.Attempt <= 0 {
		t.Fatalf("missing validation witness for %d err=%v", a.ID, err)
	}
	ctx := context.WithValue(f.ctx, approvedProposalKey{}, a)
	ctx = context.WithValue(ctx, validationReceiptKey{}, w)
	id, err := f.e.recordedAction(ctx, w.Attempt)
	if err != nil || id != result.ActionLogID {
		t.Fatalf("exact receipt lost, id=%d err=%v", id, err)
	}
	mustExec(t, f.e.pool, f.ctx, `UPDATE sage.execution_attempt
		SET pre_state=jsonb_set(pre_state,'{validation_commit,worker}','"someone-else"')`)
	if id, err := f.e.recordedAction(ctx, w.Attempt); id != 0 {
		t.Errorf("copied receipt returned %d err=%v", id, err)
	}
	inserted := false
	id, err = f.e.writeAttempt(ctx, w.Attempt, nil, nil, func(actionLogWriter) (int64, error) {
		inserted = true
		return 0, errors.New("must not insert a second receipt")
	})
	if err == nil || id != 0 || inserted {
		t.Errorf("retry returned id=%d err=%v inserted=%t", id, err, inserted)
	}
	f.refuseOtherAttempt(t, ctx, w)
	f.assertRows(t, true, false)
}

func (f pendingValidation) refuseOtherAttempt(t *testing.T, ctx context.Context,
	w *validationWitness) {
	t.Helper()
	mustExec(t, f.e.pool, f.ctx, `UPDATE sage.execution_attempt
		SET state='indeterminate',action_id=NULL,settled_at=NULL,
		operation='ANALYZE public.g7_orders',pre_state='{}'::jsonb`)
	err := f.e.unrecorded(ctx, w.Attempt, errors.New("receipt unavailable"))
	var intact bool
	read := f.e.pool.QueryRow(f.ctx, `SELECT state='indeterminate' AND action_id IS NULL
		AND operation='ANALYZE public.g7_orders' FROM sage.execution_attempt WHERE id=$1`,
		w.Attempt).Scan(&intact)
	if !errors.Is(err, ErrIndeterminate) || !intact || read != nil {
		t.Errorf("other attempt changed, intact=%t err=%v read=%v", intact, err, read)
	}
}
