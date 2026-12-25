package recommendation

import (
	"strings"
	"testing"
)

// Rebinding a startup-era approval to today's open finding would give it
// evidence that the original approver never saw. Exercise repeated starts.
func TestOrdinarySignalMigrationNeverInheritsApproval(t *testing.T) {
	pool, ctx := isolatedPool(t)
	sql := "SELECT pg_cancel_backend(5151)"
	id := seedFinding(t, ctx, pool, "lock_chain", "pid:5151", sql, "")
	other := seedFinding(t, ctx, pool, "sre_action", "sre_proposal:fixture", "", "")
	_, err := pool.Exec(ctx, `UPDATE sage.findings SET detail=jsonb_build_object(
		'signal_generation',$2::text) WHERE id=$1`, id, "v1:"+strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	actor := 7
	q := queueRow(t, ctx, pool, id, sql, "", "approved", &actor)
	typed := queueRow(t, ctx, pool, other, sql, "", "pending", nil)
	_, err = pool.Exec(ctx, `UPDATE sage.action_queue SET identity_key='sre_proposal:fixture'
		WHERE id=$1`, typed)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		report, err := MigrateLegacy(ctx, pool, "orders")
		if err != nil || report.QueueLinked != 0 || report.ApprovalsMigrated != 0 {
			t.Fatalf("startup rebound approval: %+v err=%v", report, err)
		}
		for key, want := range map[int]string{q: "superseded", typed: "pending"} {
			var state string
			err := pool.QueryRow(ctx, `SELECT status FROM sage.action_queue WHERE id=$1
				AND recommendation_id IS NULL`, key).Scan(&state)
			if err != nil || state != want {
				t.Fatalf("queue %d status=%s want %s err=%v", key, state, want, err)
			}
		}
	}
}
