package executor

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Independent maintenance can proceed after every client-side check. Wait
// for the actual drop backend to queue on our lock before reusing the name.
// The server looks the name up again once it has the lock: only the approved
// index may go, whatever its old name leads to by then.
func TestObservedDropServerWait(t *testing.T) {
	f := agedIndex(t)
	mustExec(t, f.pool, t.Context(), "CREATE INDEX spare ON public.orders(code)")
	id := f.finding(t, "unused_index", "idx_b", observedIDs(t, f))
	var original, other int64
	err := f.pool.QueryRow(t.Context(), `SELECT 'public.idx_b'::regclass::bigint,
        'public.spare'::regclass::bigint`).Scan(&original, &other)
	if err != nil || original == other || original == 0 || other == 0 {
		t.Fatalf("expected two distinct indexes %d %d %v", original, other, err)
	}
	done := make(chan error, 1)
	f.e.indexDropHooks.beforeDrop = func(ctx context.Context) error {
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			"LOCK TABLE ONLY public.orders IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		go func() { done <- swapWhileWaiting(t.Context(), tx) }()
		return nil
	}
	action, err := f.approve(t, id, "idx_b")
	select {
	case swapErr := <-done:
		if swapErr != nil {
			t.Fatalf("did not reach server race: %v; action: %v", swapErr, err)
		}
	case <-time.After(6 * time.Second):
		t.Fatalf("lock test was not entered: %v", err)
	}
	if action <= 0 || err != nil || indexOIDExists(t, f, original) ||
		!stillUsable(t, f, other, "public.idx_b") {
		t.Fatalf("server changed an unapproved index, original=%d other=%d action=%d err=%v",
			original, other, action, err)
	}
}

func swapWhileWaiting(parent context.Context, tx pgx.Tx) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	defer tx.Rollback(parent)
	for {
		var waiting bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (
            SELECT FROM pg_catalog.pg_locks l WHERE l.locktype='relation'
            AND l.relation='public.orders'::regclass AND NOT l.granted
            AND l.mode='ShareUpdateExclusiveLock'
            AND pg_backend_pid()=ANY(pg_blocking_pids(l.pid)))`).Scan(&waiting)
		if err != nil {
			return err
		}
		if waiting {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	_, err := tx.Exec(ctx, `ALTER INDEX IF EXISTS public.idx_b RENAME TO idx_prior;
        ALTER INDEX public.spare RENAME TO idx_b`)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func indexOIDExists(t *testing.T, f twinFixture, oid int64) bool {
	t.Helper()
	var ok bool
	if err := f.pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM pg_catalog.pg_class
		WHERE oid = $1::bigint::oid)`, oid).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func stillUsable(t *testing.T, f twinFixture, oid int64, name string) bool {
	t.Helper()
	var ok bool
	err := f.pool.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM pg_catalog.pg_index
        WHERE indexrelid::bigint=$1 AND indexrelid=to_regclass($2)
        AND indisvalid AND indisready AND indislive)`, oid, name).Scan(&ok)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}
