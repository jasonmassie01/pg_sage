package lockqueue

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// The hold is before the held read: a statement held at its first
// pg_blocking_pids() call reads the lock state as during left it (the DDL
// no longer waits), and the call is recorded with its pid.
func TestTracer_HoldsTheStatementBeforeItsFirstBlockingPidsRead(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	r := StartReaders(t, dsn, "public.lq_trace_pids", 1)
	tr := NewTracer(t, dsn)
	sql := Instrument(t, "SELECT pg_catalog.pg_blocking_pids($1)")
	var got []int
	ran := false
	calls := tr.Run(t, AtBlockingPids, func() { ran = true; r.Commit(t, 0) },
		func(ctx context.Context, conn *pgx.Conn) error {
			return conn.QueryRow(ctx, sql, r.DDL).Scan(&got)
		})
	if !ran || len(got) != 0 {
		t.Fatalf("during ran %v; the held read saw DDL %d blocked by %v, want nobody "+
			"(reader %d committed during the hold)", ran, r.DDL, got, r.PIDs[0])
	}
	if !slices.Equal(calls, []int{r.DDL}) {
		t.Fatalf("recorded calls %v, want [%d]", calls, r.DDL)
	}
}

// stateOf is pid's state as the transaction's activity shows it.
const stateOf = `SELECT coalesce(state, '') FROM pg_stat_activity WHERE pid = $1`

// The hold is before the clear, and the clear is real: a transaction that
// read the activity before the held statement reads it afresh after it.
func TestTracer_HoldsTheStatementBeforeItsClear(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	r := StartReaders(t, dsn, "public.lq_trace_clear", 1)
	tr := NewTracer(t, dsn)
	sql := Instrument(t, "SELECT pg_stat_clear_snapshot()")
	var before, after string
	tr.Run(t, AtClear, func() { r.Work(t, 0) }, func(ctx context.Context, conn *pgx.Conn) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if err := tx.QueryRow(ctx, stateOf, r.PIDs[0]).Scan(&before); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
		return tx.QueryRow(ctx, stateOf, r.PIDs[0]).Scan(&after)
	})
	if before != "idle in transaction" || after != "active" {
		t.Fatalf("reader %d before the held clear %q, after it %q; want idle in "+
			"transaction, then active", r.PIDs[0], before, after)
	}
}

// Without a point the statement runs through, and its calls are recorded
// in order.
func TestTracer_RecordsTheCallsOfAStatementItDoesNotHold(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	tr := NewTracer(t, dsn)
	sql := Instrument(t, "SELECT pg_blocking_pids(p) FROM unnest($1::int[]) "+
		"WITH ORDINALITY AS u(p, n) ORDER BY n")
	calls := tr.Run(t, NoHold, func() { t.Fatal("during ran without a hold") },
		func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, sql, []int{7, 0, 3})
			return err
		})
	if !slices.Equal(calls, []int{7, 0, 3}) {
		t.Fatalf("recorded calls %v, want [7 0 3]", calls)
	}
}

// Error propagation: a statement that ends without reaching its point,
// or fails, fails the test with the reason; the Tracer's cleanups end its
// sessions and drop its functions.
func TestTracer_ReportsAStatementThatNeverReachesItsPoint(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	sql := "SELECT public.lockqueue_blocking_pids(0)"
	fatals, _ := runFatal(func(tb testing.TB) {
		NewTracer(tb, dsn).Run(tb, AtClear, func() { tb.Fatal("during ran") },
			func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, sql)
				return err
			})
	})
	if len(fatals) != 1 || !strings.Contains(fatals[0], "without reaching clear") {
		t.Fatalf("fatals = %q, want one: ended without reaching clear", fatals)
	}
	fatals, _ = runFatal(func(tb testing.TB) {
		NewTracer(tb, dsn).Run(tb, NoHold, func() {},
			func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, "SELECT 1/0")
				return err
			})
	})
	if len(fatals) != 1 || !strings.Contains(fatals[0], "division by zero") {
		t.Fatalf("fatals = %q, want the statement's error", fatals)
	}
	if functionExists(t, observer(t, dsn), "lockqueue_hold") {
		t.Error("the Tracer's functions outlived its test")
	}
}

func functionExists(t *testing.T, conn *pgx.Conn, name string) bool {
	t.Helper()
	var n int
	if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM pg_proc
		WHERE proname = $1 AND pronamespace = 'public'::regnamespace`, name).
		Scan(&n); err != nil {
		t.Fatalf("read pg_proc: %v", err)
	}
	return n > 0
}
