package analyzer

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/selfload"
)

// A backend reads every session's activity once per transaction, at its
// first activity call, and pg_locks live. A pg_sage backend that locked
// after the activity read has a lock row and no activity row: its NULL
// application_name passed the pg_sage exclusion, and its own lock made a
// clone family look in use. The analyzer's bounded read runs here in a
// transaction whose activity snapshot is older than that backend (checked
// before the read), which is the order a plan that reads pg_stat_activity
// first reads in.
func TestCloneSessionsIgnorePgSageLockAfterActivityRead(t *testing.T) {
	pool := phase2Pool(t)
	ctx := context.Background()
	for _, s := range []string{"DROP SCHEMA IF EXISTS tenant_990003, tenant_990004 CASCADE",
		"CREATE SCHEMA tenant_990003", "CREATE TABLE tenant_990003.orders (id int)",
		"CREATE SCHEMA tenant_990004", "CREATE TABLE tenant_990004.orders (id int)"} {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			"DROP SCHEMA IF EXISTS tenant_990003, tenant_990004 CASCADE")
	})
	w := selfload.New(t, testdb.SkipUnlessLive(t))
	appPID := w.HoldShare(t, "tenant_990003.orders", false)
	sagePID := 0
	stale := catalogread.WithBeforeStatement(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return selfload.AfterActivityRead(ctx, tx, []int{appPID}, func() []int {
			sagePID = w.HoldShare(t, "tenant_990004.orders", true)
			return []int{sagePID}
		})
	})
	a := New(pool, phase2Config(), nil, nil, nil, nil, nil, noopLog)
	schemas, _, err := a.loadCloneSessions(stale)
	if err != nil {
		t.Fatalf("load sessions: %v", err)
	}
	if sagePID == 0 {
		t.Fatal("the read did not run its before-statement hook: no pg_sage backend " +
			"locked after its activity read")
	}
	if schemas["tenant_990004"] {
		t.Fatalf("pg_sage backend %d, which locked after the activity read, made "+
			"tenant_990004 look in use: %v", sagePID, schemas)
	}
	if !schemas["tenant_990003"] {
		t.Fatalf("application backend %d's lock not seen: %v", appPID, schemas)
	}
}

// The read takes the lock rows before any session's activity, whatever
// the plan, so a holder with no activity row has exited: it is not an
// application session that started between the two reads.
func TestCloneSessionsReadLocksBeforeActivity(t *testing.T) {
	a := New(phase2Pool(t), phase2Config(), nil, nil, nil, nil, nil, noopLog)
	testdb.AssertLocksReadFirst(t, a.catalog(), cloneSessionsSQL)
}
