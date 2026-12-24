package executor

import (
	"errors"
	"testing"
	"time"
)

// The sleeping backend runs concurrently. Never signal another application's session.
// The existing stale identity, invalid request and dropped receipt tests cover the
// other outcomes. Here the signal succeeds and the final result write can fail.
func TestCancelSettlesTheBoundFinding(t *testing.T) {
	for _, outcome := range []string{"delivered", "receipt_failure"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := t.Context()
			p := concDB(t)
			e, _ := cancelExecutor(p, executeVerdict())
			id, untouched := insertCancelFinding(t, p), insertCancelFinding(t, p)
			if outcome == "receipt_failure" {
				mustExec(t, p, ctx, `CREATE FUNCTION public.deny_receipt() RETURNS trigger AS $$
 BEGIN RAISE EXCEPTION 'receipt unavailable'; END $$ LANGUAGE plpgsql;
 CREATE TRIGGER deny_receipt BEFORE INSERT ON sage.action_log
 FOR EACH ROW EXECUTE FUNCTION public.deny_receipt()`)
			}
			b := startSleepingBackend(t, p, 15)
			action, err := e.CancelBackend(ctx, BackendCancel{
				Target: sleeperIdentity(t, p, b), ObservedAt: time.Now(),
				FindingID: id, ApprovedBy: 4})
			b.waitCancelled(t)
			if outcome == "delivered" && (err != nil || action <= 0) {
				t.Fatalf("missing delivered action: %d, %v", action, err)
			}
			if outcome != "delivered" && (action != 0 || !errors.Is(err, ErrExecutedButUnrecorded)) {
				t.Fatalf("lost receipt was treated as complete: %d, %v", action, err)
			}
			var linked, otherOpen bool
			err = p.QueryRow(ctx, `SELECT EXISTS (
 SELECT FROM sage.execution_attempt x JOIN sage.findings f ON x.finding_id=f.id
 WHERE x.effect_kind='backend_cancel' AND f.id=$1 AND CASE WHEN $2::bigint>0 THEN
 x.state='recorded' AND x.action_id=$2 AND f.action_log_id=$2 AND f.status='resolved'
 AND f.acted_on_at IS NOT NULL AND f.resolved_at IS NOT NULL ELSE
 x.state='executed_but_unrecorded' AND f.status='open' AND f.acted_on_at IS NULL END),
 EXISTS (SELECT FROM sage.findings WHERE id=$3 AND status='open' AND acted_on_at IS NULL)`,
				id, action, untouched).Scan(&linked, &otherOpen)
			if err != nil || !linked || !otherOpen {
				t.Fatalf("bound finding correct=%t, unrelated open=%t, err=%v", linked, otherOpen, err)
			}
		})
	}
}
