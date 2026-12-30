package executor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/store"
)

// Inject the competing change on the last connection check. Earlier admission
// checks see no committed attempt and must leave the setup intact.
func (f pendingValidation) afterAttempt(t *testing.T, a store.QueuedAction,
	change func()) func() bool {
	t.Helper()
	changed := false
	f.e.WithFreeConnections(func(ctx context.Context) (int, error) {
		var active bool
		err := f.e.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM sage.execution_attempt
			WHERE finding_id=$1 AND state='indeterminate' AND operation=$2)`,
			a.FindingID, a.ProposedSQL).Scan(&active)
		if err == nil && active && !changed {
			change()
			changed = true
		}
		return minFreeConnections, err
	})
	return func() bool { return changed }
}

func TestMigrationValidationRechecksLiveApprovalOnDDLConnection(t *testing.T) {
	cases := map[string]string{
		"expiry":   `UPDATE sage.action_queue SET expires_at=clock_timestamp()-interval '1 s'`,
		"worker":   `UPDATE sage.action_queue SET worker='another-worker'`,
		"slot":     `UPDATE sage.action_queue SET holds_change_slot=false`,
		"approval": `UPDATE sage.action_queue SET proposed_by='user:99'`,
		"finding":  `UPDATE sage.findings SET recommended_sql='ANALYZE public.g7_orders'`,
		"source":   `UPDATE sage.findings SET detail=detail-'proof'`,
		"attempt":  `UPDATE sage.execution_attempt SET operation='ANALYZE public.g7_orders'`,
	}
	for name, sql := range cases {
		t.Run(name, func(t *testing.T) {
			f := newPendingValidation(t)
			if f.digest == "" {
				return
			}
			mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
			a := f.approve(t, f.propose(t))
			changed := f.afterAttempt(t, a, func() {
				tag, err := f.e.pool.Exec(f.ctx, sql)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("could not exercise competing writer: %v %v", tag, err)
				}
			})
			result, err := f.e.RunApprovedAction(f.ctx, a, 8)
			var clear bool
			read := f.e.pool.QueryRow(f.ctx, `SELECT q.action_log_id IS NULL
				AND q.status <> 'executed' AND f.acted_on_at IS NULL
				AND NOT EXISTS (SELECT FROM sage.action_log WHERE finding_id=f.id)
				FROM sage.action_queue q JOIN sage.findings f ON q.finding_id=f.id
				WHERE q.id=$1`, a.ID).Scan(&clear)
			f.assertRows(t, false, false)
			if !changed() || err == nil || result.ActionLogID != 0 || !clear || read != nil {
				t.Fatalf("changed=%v clear=%v run=%+v err=%v read=%v",
					changed(), clear, result, err, read)
			}
		})
	}
}

func TestMigrationValidationRechecksLivePolicyAfterWait(t *testing.T) {
	for _, what := range []string{"disabled", "policy", "stop"} {
		t.Run(what, func(t *testing.T) {
			f := newPendingValidation(t)
			if f.digest == "" {
				return
			}
			mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
			a := f.approve(t, f.propose(t))
			changed := f.afterAttempt(t, a, func() {
				switch what {
				case "disabled":
					f.e.SetExecutorEnabled(false)
				case "policy":
					doc := policy.UnattendedProfile()
					doc.AllowedChangeClasses = []policy.ChangeClass{policy.ChangeAnalyze}
					f.e.EnableStandingPolicyDocument(doc, time.Now)
				case "stop":
					f.e.WithEmergencyStopCheck(func(context.Context) bool { return true })
				}
			})
			result, err := f.e.RunApprovedAction(f.ctx, a, 8)
			f.assertRows(t, false, false)
			if !changed() || err == nil || result.VerificationStatus == "verified" {
				t.Fatalf("changed=%v result=%+v err=%v", changed(), result, err)
			}
		})
	}
}

func TestMigrationValidationRejectsRevisedSourceAtReceipt(t *testing.T) {
	for _, outcome := range []string{"success", "failure"} {
		t.Run(outcome, func(t *testing.T) {
			f := newPendingValidation(t)
			if f.digest == "" {
				return
			}
			success := outcome == "success"
			if success {
				mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
			}
			a := f.approve(t, f.propose(t))
			// Simulate a change at ledger insertion, after the DDL transaction ends.
			mustExec(t, f.e.pool, f.ctx, `CREATE FUNCTION public.revise_source() RETURNS trigger
				LANGUAGE plpgsql AS $$ BEGIN
					UPDATE sage.findings SET detail=detail-'proof' WHERE id=NEW.finding_id;
					RETURN NEW;
				END $$;
				CREATE TRIGGER g7_change BEFORE INSERT ON sage.action_log
				FOR EACH ROW EXECUTE FUNCTION public.revise_source()`)
			result, err := f.e.RunApprovedAction(f.ctx, a, 8)
			f.assertRows(t, success, !success)
			var uncredited bool
			read := f.e.pool.QueryRow(f.ctx, `SELECT q.action_log_id IS NULL
				AND f.acted_on_at IS NULL AND f.status='open' AND f.detail->>'proof'=$2
				AND x.action_id IS NULL AND (x.pre_state ? 'validation_commit')=$3
				AND NOT EXISTS (SELECT FROM sage.action_log WHERE finding_id=f.id)
				FROM sage.action_queue q JOIN sage.findings f ON q.finding_id=f.id
				JOIN sage.execution_attempt x ON x.finding_id=f.id WHERE q.id=$1`,
				a.ID, f.digest, success).Scan(&uncredited)
			want := ErrIndeterminate
			if success {
				want = ErrExecutedButUnrecorded
			}
			if !errors.Is(err, want) || result.ActionLogID != 0 || !uncredited || read != nil {
				t.Fatalf("uncredited=%v result=%+v err=%v read=%v", uncredited, result, err, read)
			}
		})
	}
}
