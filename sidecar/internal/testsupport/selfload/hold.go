package selfload

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
)

// HoldShare opens a new session, configured like pg_sage's pools when
// sage is set (else named AppName), that holds ACCESS SHARE on table in
// an open transaction until the test ends, and returns its pid. The lock
// is granted when HoldShare returns; the session is one of the
// workload's, so it is gone from pg_stat_activity at cleanup.
func (w *Workload) HoldShare(t testing.TB, table string, sage bool) int {
	t.Helper()
	conn := connect(t, w.DSN, AppName, sage)
	pid := pidOf(t, conn)
	w.pids = append(w.pids, pid)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, sql := range []string{"BEGIN", "LOCK TABLE " + table + " IN ACCESS SHARE MODE"} {
		if _, err := conn.Exec(context.Background(), sql); err != nil {
			t.Fatalf("selfload: %s: %v", sql, err)
		}
	}
	return pid
}

// QueueOn opens a new session, configured like pg_sage's pools when sage
// is set (else named AppName), that reads table until the test ends, and
// returns its pid once the read waits for its lock: someone must hold
// table in ACCESS EXCLUSIVE mode, as the application holder holds
// AppTable. The session is one of the workload's.
func (w *Workload) QueueOn(t testing.TB, table string, sage bool) int {
	t.Helper()
	pid := w.background(t, sage, "SELECT count(*) AS selfload_wait FROM "+table)
	w.await(t, map[int]string{pid: "Lock"})
	return pid
}

// AfterActivityRead takes tx's snapshot of every session's activity, then
// runs start, which opens sessions that hold or wait for locks and
// returns their pids. From inside tx it checks that they are what a
// statement whose plan reads pg_stat_activity before pg_locks sees of a
// session that locked in between: in pg_locks, which is read live, and
// not in tx's activity snapshot, which the sessions of before (started
// earlier) are in.
func AfterActivityRead(ctx context.Context, tx pgx.Tx, before []int,
	start func() []int) error {
	if _, err := tx.Exec(ctx, "SELECT count(*) FROM pg_catalog.pg_stat_activity"); err != nil {
		return fmt.Errorf("selfload: read activity: %w", err)
	}
	after := start()
	if len(after) == 0 {
		return errors.New("selfload: no session started after the activity read")
	}
	var seenBefore, seenAfter, locking int
	err := tx.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM pg_catalog.pg_stat_activity WHERE pid = ANY($1)),
		(SELECT count(*) FROM pg_catalog.pg_stat_activity WHERE pid = ANY($2)),
		(SELECT count(DISTINCT pid) FROM pg_catalog.pg_locks WHERE pid = ANY($2))`,
		before, after).Scan(&seenBefore, &seenAfter, &locking)
	switch {
	case err != nil:
		return fmt.Errorf("selfload: check the activity snapshot: %w", err)
	case seenBefore != len(before):
		return fmt.Errorf("selfload: %d of the sessions started before the activity "+
			"read (%v) are in it, want all", seenBefore, before)
	case seenAfter != 0:
		return fmt.Errorf("selfload: %d of the sessions started after the activity "+
			"read (%v) are in it, want none", seenAfter, after)
	case locking != len(after):
		return fmt.Errorf("selfload: %d of the sessions started after the activity "+
			"read (%v) hold or wait for a lock, want all", locking, after)
	}
	return nil
}
