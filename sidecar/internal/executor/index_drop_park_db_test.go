package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// An approved index is renamed, checked and then dropped, so its name can
// lead nowhere else (index_drop_park.go). These tests run on PostgreSQL.

func (f twinFixture) oid(t *testing.T, name string) int64 {
	t.Helper()
	var oid int64
	if err := f.pool.QueryRow(t.Context(), `SELECT COALESCE(to_regclass($1)::oid::bigint, 0)`,
		name).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	return oid
}

func (f twinFixture) parkedCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_class
		WHERE relname LIKE 'pg\_sage\_drop\_%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Another session takes the free name between the rename and the drop, and
// the undo must not touch that newcomer either.
func TestParkedDropLeavesTheNewcomer(t *testing.T) {
	f := agedIndex(t)
	approved := f.oid(t, "public.idx_b")
	id := f.finding(t, "unused_index", "idx_b", observedIDs(t, f))
	var newcomer int64
	f.e.indexDropHooks.afterPark = func(ctx context.Context) error {
		if f.has(t, "idx_b") || f.oid(t, fmt.Sprintf("public.pg_sage_drop_%d", approved)) !=
			approved {
			t.Error("the approved index is not parked under its own OID")
		}
		_, err := f.pool.Exec(ctx, "CREATE INDEX idx_b ON public.orders (code)")
		newcomer = f.oid(t, "public.idx_b")
		return err
	}
	action, err := f.approve(t, id, "idx_b")
	if err != nil || action <= 0 || indexOIDExists(t, f, approved) ||
		!stillUsable(t, f, newcomer, "public.idx_b") {
		t.Fatalf("drop = %d %v, want only index %d gone", action, err, approved)
	}
	var sql, name string
	if err := f.pool.QueryRow(t.Context(), `SELECT sql_executed,
		before_state -> 'parked_index' ->> 'name' FROM sage.action_log WHERE id = $1`, action).
		Scan(&sql, &name); err != nil || sql != dropStatement("idx_b") || name != "idx_b" {
		t.Errorf("recorded %q for %q (%v), want the approved statement", sql, name, err)
	}
	if err := f.e.RollbackAction(t.Context(), action, "undo"); err == nil {
		t.Error("the undo succeeded although another index has the name")
	}
	if !stillUsable(t, f, newcomer, "public.idx_b") {
		t.Error("the undo changed the index that took the name")
	}
}

// lockOrders blocks a drop on public.orders with mode until the returned end.
func (f twinFixture) lockOrders(t *testing.T, mode string) func() {
	t.Helper()
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "LOCK TABLE public.orders IN "+mode+" MODE"); err != nil {
		t.Fatal(err)
	}
	return func() { _ = tx.Rollback(context.Background()) }
}

// A drop that cannot get its lock changes nothing: the same index has its
// name, works, and the same finding can be approved again.
func TestParkedDropRestoresTheNameOnLockTimeout(t *testing.T) {
	f := agedIndex(t)
	approved, def := f.oid(t, "public.idx_b"), indexDef(t, t.Context(), f.pool, "idx_b")
	id := f.finding(t, "unused_index", "idx_b", observedIDs(t, f))
	var end func()
	f.e.indexDropHooks.afterPark = func(context.Context) error {
		end = f.lockOrders(t, "SHARE UPDATE EXCLUSIVE")
		return nil
	}
	d, err := f.e.planIndexDrop(t.Context(), dropStatement("idx_b"), "unused_index",
		detailMap([]byte(observedIDs(t, f))))
	if err != nil {
		t.Fatal(err)
	}
	err = f.e.execConcurrentDDL(d.begin(t.Context(), nil), d.statement, nil, WithLockTimeout(300))
	end()
	if !errors.Is(err, ErrLockNotAvailable) {
		t.Fatalf("blocked drop = %v, want the lock timeout", err)
	}
	if !stillUsable(t, f, approved, "public.idx_b") || f.parkedCount(t) != 0 ||
		indexDef(t, t.Context(), f.pool, "idx_b") != def {
		t.Fatal("the index did not get its name back unchanged")
	}
	f.e.indexDropHooks.afterPark = nil
	if action, err := f.approve(t, id, "idx_b"); err != nil || action <= 0 || f.has(t, "idx_b") {
		t.Fatalf("second try = %d %v, want the drop", action, err)
	}
}

// An emergency stop in the middle of the drop: PostgreSQL has marked the
// index invalid by then, but it must be findable under its own name.
func TestParkedDropRestoresTheNameOnEmergencyStop(t *testing.T) {
	f := agedIndex(t)
	approved := f.oid(t, "public.idx_b")
	id := f.finding(t, "unused_index", "idx_b", observedIDs(t, f))
	end := f.lockOrders(t, "ACCESS SHARE")
	defer end()
	done := make(chan error, 1)
	go func() {
		_, err := f.approve(t, id, "idx_b")
		done <- err
	}()
	waitDropBlocked(t, f)
	if _, err := f.e.CancelInFlight("test"); err != nil {
		t.Errorf("stop = %v", err)
	}
	var stopped *StoppedError
	if err := <-done; !errors.As(err, &stopped) {
		t.Fatalf("stopped drop = %v, want the stop", err)
	}
	if f.oid(t, "public.idx_b") != approved || f.parkedCount(t) != 0 {
		t.Fatal("the stop left the index under its parked name")
	}
}

func waitDropBlocked(t *testing.T, f twinFixture) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
		var waiting bool
		if err := f.pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'
			  AND query LIKE 'DROP INDEX CONCURRENTLY %pg_sage_drop_%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the drop never waited for the open transaction")
}

// crashAfterPark leaves idx_b as a process that died between the rename and
// the drop does: renamed, with the attempt that recorded its name.
func crashAfterPark(t *testing.T, f twinFixture) int64 {
	t.Helper()
	oid := f.oid(t, "public.idx_b")
	id := f.finding(t, "unused_index", "idx_b", observedIDs(t, f))
	mustExec(t, f.pool, t.Context(), fmt.Sprintf(`INSERT INTO sage.execution_attempt
		(database_name, finding_id, content_hash, idempotency_key, operation, inverse,
		 pre_state)
		VALUES (current_database(), %d, 'h', 'finding:%[1]d', 'drop', '',
		 jsonb_build_object(
		 'parked_index', jsonb_build_object('oid', %d, 'schema', 'public', 'name', 'idx_b')))`,
		id, oid))
	mustExec(t, f.pool, t.Context(),
		fmt.Sprintf("ALTER INDEX public.idx_b RENAME TO pg_sage_drop_%d", oid))
	return oid
}

func TestParkedIndexAfterACrash(t *testing.T) {
	f := newIndexDropFixture(t)
	t.Run("the next cycle restores the name once", func(t *testing.T) {
		f.reset(t, observedDDL)
		oid := crashAfterPark(t, f)
		f.e.RunCycle(t.Context(), true)
		if f.has(t, "idx_b") {
			t.Fatal("a replica cycle changed the catalog")
		}
		f.e.RunCycle(t.Context(), false)
		if !stillUsable(t, f, oid, "public.idx_b") || f.parkedCount(t) != 0 {
			t.Fatal("the cycle did not restore the name")
		}
		if err := f.e.resumeParkedIndexes(t.Context()); err != nil ||
			!stillUsable(t, f, oid, "public.idx_b") {
			t.Fatalf("a second pass = %v, want nothing to do", err)
		}
	})
	t.Run("a drop still running keeps its index", func(t *testing.T) {
		f.reset(t, observedDDL)
		oid := crashAfterPark(t, f)
		tx, err := f.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		// A running drop holds this lock on its index.
		if _, err := tx.Exec(t.Context(), fmt.Sprintf(
			"ALTER INDEX public.pg_sage_drop_%d SET (fillfactor = 90)", oid)); err != nil {
			t.Fatal(err)
		}
		err = f.e.resumeParkedIndexes(t.Context())
		_ = tx.Rollback(t.Context())
		if err != nil || f.has(t, "idx_b") || f.parkedCount(t) != 1 {
			t.Fatalf("resume under a running drop = %v, want no change", err)
		}
	})
	t.Run("no change under an emergency stop or a disabled executor", func(t *testing.T) {
		f.reset(t, observedDDL)
		oid := crashAfterPark(t, f)
		if err := SetEmergencyStop(t.Context(), f.pool, true, "test"); err != nil {
			t.Fatal(err)
		}
		if err := f.e.resumeParkedIndexes(t.Context()); err == nil || f.has(t, "idx_b") {
			t.Fatalf("resume during a stop = %v, want the index to wait", err)
		}
		if err := SetEmergencyStop(t.Context(), f.pool, false, "test"); err != nil {
			t.Fatal(err)
		}
		f.e.SetExecutorEnabled(false)
		if err := f.e.resumeParkedIndexes(t.Context()); err == nil || f.has(t, "idx_b") {
			t.Fatalf("resume while disabled = %v, want the index to wait", err)
		}
		f.e.SetExecutorEnabled(true)
		if err := f.e.resumeParkedIndexes(t.Context()); err != nil ||
			!stillUsable(t, f, oid, "public.idx_b") {
			t.Fatalf("resume after both = %v, want the name back", err)
		}
	})
	t.Run("a taken name stays with its new index", func(t *testing.T) {
		f.reset(t, observedDDL)
		oid := crashAfterPark(t, f)
		mustExec(t, f.pool, t.Context(), "CREATE INDEX idx_b ON public.orders (code)")
		newcomer := f.oid(t, "public.idx_b")
		err := f.e.resumeParkedIndexes(t.Context())
		if err == nil || !stillUsable(t, f, newcomer, "public.idx_b") ||
			!stillUsable(t, f, oid, fmt.Sprintf("public.pg_sage_drop_%d", oid)) {
			t.Fatalf("resume = %v, want both indexes kept and the problem named", err)
		}
	})
}

func TestParkedIndexWithoutARecordOrOwnOID(t *testing.T) {
	f := newIndexDropFixture(t, observedDDL)
	oid := f.oid(t, "public.idx_b")
	parked := fmt.Sprintf("pg_sage_drop_%d", oid)
	mustExec(t, f.pool, t.Context(), "ALTER INDEX public.idx_b RENAME TO "+parked)
	// A user's index that only looks parked is not ours.
	mustExec(t, f.pool, t.Context(), "CREATE INDEX pg_sage_drop_1 ON public.orders (code)")
	err := f.e.resumeParkedIndexes(t.Context())
	if err == nil || !strings.Contains(err.Error(), "no record of its name") ||
		strings.Contains(err.Error(), "pg_sage_drop_1:") ||
		f.oid(t, "public."+parked) != oid || !f.has(t, "pg_sage_drop_1") {
		t.Fatalf("resume = %v, want index %d named and nothing renamed", err, oid)
	}
}

// A replacement keeps its old index's name in its own record.
func TestParkedIndexOfAReplacement(t *testing.T) {
	f := newIndexDropFixture(t, `CREATE INDEX "Old ""idx""" ON public.orders (status)`)
	oid := f.oid(t, `public."Old ""idx"""`)
	mustExec(t, f.pool, t.Context(), fmt.Sprintf(`INSERT INTO sage.index_replace (table_name,
		new_index, create_sql, drop_sql, old_index, old_index_oid, old_definition, rollback_sql,
		state) VALUES ('public.orders', 'public.n', 'c', 'd', 'public."Old ""idx"""', %d, 'x', 'r',
		'dropping')`, oid))
	mustExec(t, f.pool, t.Context(),
		fmt.Sprintf(`ALTER INDEX public."Old ""idx""" RENAME TO pg_sage_drop_%d`, oid))
	if err := f.e.resumeParkedIndexes(t.Context()); err != nil ||
		f.oid(t, `public."Old ""idx"""`) != oid {
		t.Fatalf("resume = %v, want the quoted name back", err)
	}
}

// A role that owns the schema but not the table may drop the index and may
// not rename it. pg_sage must refuse, not drop it by name.
func TestParkNeedsTheOwner(t *testing.T) {
	f := newIndexDropFixture(t, observedDDL)
	role := fmt.Sprintf("ix_schema_owner_%d", time.Now().UnixNano())
	mustExec(t, f.pool, t.Context(), "CREATE ROLE "+role)
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), "DROP OWNED BY "+role+"; DROP ROLE "+role)
	})
	mustExec(t, f.pool, t.Context(), "CREATE SCHEMA own AUTHORIZATION "+role)
	mustExec(t, f.pool, t.Context(), "CREATE TABLE own.t (a int); CREATE INDEX t_a ON own.t (a)")
	oid := f.oid(t, "own.t_a")
	conn, err := f.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), "SET ROLE "+role); err != nil {
		t.Fatal(err)
	}
	d := &indexDrop{e: f.e, drop: indexFacts{Schema: "own", Name: "t_a", OID: uint32(oid)}}
	err = d.park(t.Context(), pooledSession{Conn: conn})
	if _, resetErr := conn.Exec(t.Context(), "RESET ROLE"); resetErr != nil {
		t.Fatalf("the session is not usable after a refused rename: %v", resetErr)
	}
	var refusal *IndexDropRefusal
	if !errors.As(err, &refusal) || refusal.Code() != "missing_privilege" || d.parked ||
		f.oid(t, "own.t_a") != oid {
		t.Fatalf("park = %v, want a privilege refusal and the index unchanged", err)
	}
}

// Names that need quoting, and the longest name PostgreSQL stores.
func TestParkedDropWithUnusualNames(t *testing.T) {
	f := newIndexDropFixture(t)
	for _, name := range []string{`Idx "B" x`, strings.Repeat("n", 63), "Ünï — \\ x"} {
		f.reset(t)
		quoted := pgx.Identifier{"public", name}.Sanitize()
		mustExec(t, f.pool, t.Context(), "CREATE INDEX "+pgx.Identifier{name}.Sanitize()+
			" ON public.orders (status)")
		d, err := f.e.planIndexDrop(t.Context(), "DROP INDEX CONCURRENTLY "+quoted, "", nil)
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		fail := errors.New("fail after the rename")
		f.e.indexDropHooks.afterPark = func(context.Context) error { return fail }
		ctx := d.begin(t.Context(), nil)
		if err := f.e.execConcurrentDDL(ctx, d.statement, nil); !errors.Is(err, fail) ||
			f.oid(t, quoted) != int64(d.drop.OID) {
			t.Errorf("%q: failed drop = %v, want the exact name back", name, err)
		}
		f.e.indexDropHooks.afterPark = nil
		if err := f.e.execConcurrentDDL(ctx, d.statement, nil); err != nil ||
			indexOIDExists(t, f, int64(d.drop.OID)) || f.parkedCount(t) != 0 {
			t.Errorf("%q: drop = %v, want the index gone", name, err)
		}
	}
}

// Two approvals of the same index at once: one drop, no leftover.
func TestParkedDropConcurrentApprovals(t *testing.T) {
	f := agedIndex(t)
	other := f.oid(t, "public.orders_pkey")
	id := f.finding(t, "unused_index", "idx_b", observedIDs(t, f))
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := f.approve(t, id, "idx_b")
			errs <- err
		}()
	}
	won := 0
	for range 2 {
		if err := <-errs; err == nil {
			won++
		}
	}
	if won != 1 || f.has(t, "idx_b") || f.parkedCount(t) != 0 ||
		!stillUsable(t, f, other, "public.orders_pkey") {
		t.Fatalf("%d approvals succeeded, want exactly one drop", won)
	}
}
