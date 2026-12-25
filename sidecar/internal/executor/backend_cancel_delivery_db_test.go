package executor

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// exec-attempts-07: the signal was delivered and its action recorded; a
// failed follow-up write of outcome='success' must not report the
// delivered cancel as failed (which made the SRE proposal executionFailed).
func TestCancelBackendDeliveryMarkFailureStillReturnsAction(t *testing.T) {
	pool, ctx := requireDB(t)
	backend := startSleepingBackend(t, pool, 10)
	exec, _ := cancelExecutor(pool, executeVerdict())
	findingID := insertCancelFinding(t, pool)
	sql := cancelSQL(int32(backend.pid))
	mustExec(t, pool, ctx, fmt.Sprintf(`CREATE FUNCTION public.fail_delivery_mark()
 RETURNS trigger AS $$ BEGIN
  IF NEW.outcome = 'success' AND NEW.sql_executed = %s THEN
   RAISE EXCEPTION 'delivery mark unavailable';
  END IF;
  RETURN NEW;
 END $$ LANGUAGE plpgsql;
 CREATE TRIGGER fail_delivery_mark BEFORE UPDATE ON sage.action_log
 FOR EACH ROW EXECUTE FUNCTION public.fail_delivery_mark()`, quoteLiteralSQL(sql)))
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS fail_delivery_mark
			ON sage.action_log; DROP FUNCTION IF EXISTS public.fail_delivery_mark()`)
	})

	actionID, err := exec.CancelBackend(ctx, BackendCancel{
		Target: sleeperIdentity(t, pool, backend), ObservedAt: time.Now(),
		FindingID: findingID, ApprovedBy: 3})

	if err != nil || actionID <= 0 {
		t.Fatalf("CancelBackend = %d, %v; want the recorded action and no error",
			actionID, err)
	}
	backend.waitCancelled(t)
	var state string
	if err := pool.QueryRow(ctx, `SELECT state FROM sage.execution_attempt
		WHERE action_id=$1 AND effect_kind='backend_cancel'`, actionID).
		Scan(&state); err != nil || state != "recorded" {
		t.Fatalf("cancel attempt = %q, %v; want recorded", state, err)
	}
}

func quoteLiteralSQL(s string) string { return "'" + s + "'" }
