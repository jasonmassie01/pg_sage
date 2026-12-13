package migration

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/selfload"
)

// A backend reads every session's activity once per transaction, at its
// first activity call, and pg_locks live. A pg_sage session that queued
// on the table after the activity read has an ungranted lock row and no
// activity row: its NULL application_name passed the pg_sage exclusion,
// and it was counted as an application waiter, raising the DDL's risk.
// The bounded read runs here in a transaction whose activity snapshot is
// older than two such sessions (checked before the read), which is the
// order a plan that reads pg_stat_activity first reads in. One
// application session, queued before the snapshot, waits beside them: 1
// counts it alone; counting the waiters with no activity row gives 3, and
// missing the application's gives 0 or 2.
func TestRiskPendingLocksIgnorePgSageWaiterAfterActivityRead(t *testing.T) {
	pool, ctx := requireDB(t)
	w := selfload.New(t, testdb.SkipUnlessLive(t))
	app := w.StartApp(t)
	var sageWaiters []int
	stale := catalogread.WithBeforeStatement(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return selfload.AfterActivityRead(ctx, tx, []int{app.Waiter}, func() []int {
			sageWaiters = []int{w.QueueOn(t, w.AppTable, true), w.QueueOn(t, w.AppTable, true)}
			return sageWaiters
		})
	})
	ra := NewRiskAssessor(pool, func(string, string, ...any) {})
	risk := &DDLRisk{TableName: strings.TrimPrefix(w.AppTable, "public."),
		SchemaName: "public"}
	ra.fetchPendingLocks(stale, risk)
	if !risk.Measured.PendingLocks {
		t.Fatalf("pending-lock read on %s failed: %v", w.AppTable, risk.readErr)
	}
	if len(sageWaiters) != 2 {
		t.Fatalf("the read did not run its before-statement hook: %d pg_sage waiters "+
			"queued after its activity read, want 2", len(sageWaiters))
	}
	if risk.PendingLocks != 1 {
		t.Fatalf("pending locks on %s = %d, want 1: application waiter %d counted, "+
			"pg_sage waiters %v (queued after the activity read) left out",
			w.AppTable, risk.PendingLocks, app.Waiter, sageWaiters)
	}
}

// The count takes the lock rows before any session's activity, whatever
// the plan, so a waiter with no activity row has exited: it is not an
// application session that queued between the two reads.
func TestRiskPendingLocksReadLocksBeforeActivity(t *testing.T) {
	pool, _ := requireDB(t)
	ra := NewRiskAssessor(pool, func(string, string, ...any) {})
	testdb.AssertLocksReadFirst(t, ra.catalog(), pendingLocksSQL, "orders", "public")
}
