package executor

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/store"
)

func TestMigrationValidationScheduledClaimRetainsOriginalProposal(t *testing.T) {
	for _, name := range []string{"unchanged", "revised"} {
		t.Run(name, func(t *testing.T) {
			f := newPendingValidation(t)
			if f.digest == "" {
				return
			}
			mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
			a := f.propose(t)
			ctx := store.WithExpectedProposal(f.ctx, a.ProposalRef())
			closeAt := a.ExpiresAt.Add(time.Hour)
			scheduled, err := f.q.Schedule(ctx, a.ID, 8, validationDDL,
				time.Now().Add(-time.Minute), &closeAt)
			if err != nil || !scheduled.ExpiresAt.After(a.ExpiresAt) {
				t.Fatalf("schedule=%+v err=%v", scheduled, err)
			}
			unchanged := name == "unchanged"
			if !unchanged {
				mustExec(t, f.e.pool, f.ctx, "UPDATE sage.action_queue SET proposed_by='user:44'")
			}
			n := f.e.RunScheduledApprovals(f.ctx)
			f.assertRows(t, unchanged, false)
			var valid bool
			read := f.e.pool.QueryRow(f.ctx, `SELECT CASE WHEN $2 THEN
				q.status='executed' AND l.approved_by=8 AND l.approved_at=q.decided_at
				AND q.verification_status='verified'
				ELSE q.action_log_id IS NULL AND NOT EXISTS (
					SELECT FROM sage.execution_attempt WHERE finding_id=q.finding_id) END
				FROM sage.action_queue q LEFT JOIN sage.action_log l ON q.action_log_id=l.id
				WHERE q.id=$1`, a.ID, unchanged).Scan(&valid)
			if read != nil || !valid || (unchanged && n != 1) || (!unchanged && n != 0) {
				t.Fatalf("runs=%d valid=%v read=%v", n, valid, read)
			}
		})
	}
}

func TestMigrationValidationDoesNotQueueChangedTargetAfterWait(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	mustExec(t, f.e.pool, f.ctx, `UPDATE public.g7_orders SET v=8 WHERE id=2;
		CREATE FUNCTION public.validate_before_queue() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN
			ALTER TABLE public.g7_orders VALIDATE CONSTRAINT nn;
			RETURN NEW;
		END $$;
		CREATE TRIGGER g7_change BEFORE INSERT ON sage.findings
		FOR EACH ROW EXECUTE FUNCTION public.validate_before_queue()`)
	f.refuse(t, validationDDL, f.digest, 7)
	f.assertRows(t, false, false)
}
