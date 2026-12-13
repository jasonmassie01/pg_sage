package autonomy

import (
	"context"
	"testing"

	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/selfload"
)

// A backend reads every session's activity once per transaction, at its
// first activity call, and pg_locks live. A pg_sage backend that locked
// after the activity read has a lock row and no activity row: its NULL
// application_name passed the pg_sage exclusion, and its own lock made a
// clone family look in use. loadSessions runs here in a transaction whose
// activity snapshot is older than that backend (checked before the read),
// which is the order a plan that reads pg_stat_activity first reads in.
func TestLoadSessionsIgnoresPgSageLockAfterActivityRead(t *testing.T) {
	pool := requireAutonomyDB(t)
	ctx := context.Background()
	execAll(t, pool, "DROP SCHEMA IF EXISTS guard_race_app, guard_race_sage CASCADE",
		"CREATE SCHEMA guard_race_app", "CREATE TABLE guard_race_app.t (id int)",
		"CREATE SCHEMA guard_race_sage", "CREATE TABLE guard_race_sage.t (id int)")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			"DROP SCHEMA IF EXISTS guard_race_app, guard_race_sage CASCADE")
	})
	w := selfload.New(t, testdb.SkipUnlessLive(t))
	appPID := w.HoldShare(t, "guard_race_app.t", false)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	sagePID := 0
	if err := selfload.AfterActivityRead(ctx, tx, []int{appPID}, func() []int {
		sagePID = w.HoldShare(t, "guard_race_sage.t", true)
		return []int{sagePID}
	}); err != nil {
		t.Fatal(err)
	}
	locked, _, err := loadSessions(ctx, tx)
	if err != nil {
		t.Fatalf("loadSessions: %v", err)
	}
	if locked["guard_race_sage"] {
		t.Fatalf("pg_sage backend %d, which locked after the activity read, made "+
			"guard_race_sage look in use: %v", sagePID, locked)
	}
	if !locked["guard_race_app"] {
		t.Fatalf("application backend %d's lock not seen: %v", appPID, locked)
	}
}

// The read takes the lock rows before any session's activity, whatever
// the plan, so a holder with no activity row has exited: it is not an
// application session that started between the two reads.
func TestLoadSessionsReadLocksBeforeActivity(t *testing.T) {
	testdb.AssertLocksReadFirst(t, requireAutonomyDB(t), sessionsSQL)
}
