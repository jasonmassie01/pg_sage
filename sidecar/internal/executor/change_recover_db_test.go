package executor

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/store"
)

// End a real CREATE INDEX before settlement and discard the first executor.
// A different process must require the OID captured by the build watch.
func TestChangeRecoveryUsesOnlyTheWatchedIndex(t *testing.T) {
	for _, name := range []string{"confirmed", "same_name_replacement", "lost_receipt"} {
		replace := name == "same_name_replacement"
		t.Run(name, func(t *testing.T) {
			ctx, pool := t.Context(), concDB(t)
			e := concExecutor(t, pool, 5000)
			mustExec(t, pool, ctx, "CREATE TABLE public.receipt(id int)")
			e.logFn = func(_ string, format string, args ...any) { t.Logf(format, args...) }
			q, id := interruptedBuild(t, e)
			if name == "lost_receipt" {
				if _, err := pool.Exec(ctx, `UPDATE sage.execution_attempt SET
                state='executed_but_unrecorded' WHERE id=$1`, id); err != nil {
					t.Fatal(err)
				}
			}
			if replace {
				mustExec(t, pool, ctx, "DROP INDEX public.rc_idx")
				mustExec(t, pool, ctx, "CREATE INDEX rc_idx ON public.receipt(id)")
			}
			fresh := concExecutor(t, pool, 5000)
			if n, err := fresh.RecoverChanges(ctx); err != nil || n != 0 {
				t.Fatalf("live heartbeat recovered %d %v", n, err)
			}
			if _, err := pool.Exec(ctx, `UPDATE sage.action_queue SET
     heartbeat_at=now()-interval '15 minutes' WHERE id=$1`, q.ID); err != nil {
				t.Fatal(err)
			}
			for _, want := range []int{1, 0} {
				if n, err := fresh.RecoverChanges(ctx); err != nil || n != want {
					logBuildReceipt(t, e, id)
					t.Fatalf("expected %d settlements, got %d %v", want, n, err)
				}
			}
			checkRestartedBuild(t, e, q, id, replace)
		})
	}
}

func logBuildReceipt(t *testing.T, e *Executor, id int64) {
	t.Helper()
	var proof string
	err := e.pool.QueryRow(t.Context(), `SELECT jsonb_build_object(
 'state',state,'oid',pre_state->'build_oid','pid',pre_state->'build_pid',
 'start',pre_state->'build_start','qid',pre_state->'proposal'->'queue_id',
 'this_pid',pg_backend_pid())::text FROM sage.execution_attempt WHERE id=$1`, id).Scan(&proof)
	t.Logf("build proof %s: %v", proof, err)
}

func interruptedBuild(t *testing.T, e *Executor) (store.QueuedAction, int64) {
	t.Helper()
	ctx := store.WithChangeOwner(t.Context())
	const sql = "CREATE INDEX CONCURRENTLY rc_idx ON public.receipt(id)"
	const undo = "DROP INDEX CONCURRENTLY public.rc_idx"
	fid := concFinding(t, e.pool, "receipt", sql)
	as := store.NewActionStore(e.pool)
	queue, err := as.ProposeWithMetadata(ctx, nil, fid, sql, undo, "safe",
		store.ActionProposalMetadata{ActionType: "create_index_concurrently"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := as.Approve(ctx, queue, 2)
	if err != nil {
		t.Fatal(err)
	}
	ctx = context.WithValue(ctx, approvedProposalKey{}, *a)
	state := map[string]any{}
	id, err := e.beginAttempt(ctx, int64(fid), sql, undo, state, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.execConcurrentDDL(ctx, sql, state); err != nil {
		t.Fatal(err)
	}
	return *a, id
}

func checkRestartedBuild(t *testing.T, e *Executor, q store.QueuedAction, id int64, replace bool) {
	t.Helper()
	var state, status string
	var actions int
	var intact, observed bool
	err := e.pool.QueryRow(t.Context(), `SELECT x.state,q.status,
 (SELECT count(*) FROM sage.action_log WHERE finding_id=q.finding_id),
 to_regclass('public.rc_idx') IS NOT NULL,
 x.pre_state ? 'build_oid' AND x.pre_state ? 'build_pid' AND x.pre_state ? 'build_start'
 FROM sage.action_queue q JOIN sage.execution_attempt x ON x.finding_id=q.finding_id
 WHERE q.id=$1 AND x.id=$2`, q.ID, id).Scan(&state, &status, &actions, &intact, &observed)
	if err != nil || !intact || !observed {
		t.Fatalf("intact %v observed %v %v", intact, observed, err)
	}
	if replace {
		if state != "indeterminate" || status != "indeterminate" || actions != 0 {
			t.Fatalf("replacement inherited receipt %s %s %d", state, status, actions)
		}
	} else if state != "recorded" || status != "executed" || actions != 1 {
		t.Fatalf("expected one receipt %s %s %d", state, status, actions)
	}
}

func TestChangeRecoveryReleasesAnAbandonedClaim(t *testing.T) {
	ctx, pool := store.WithChangeOwner(t.Context()), concDB(t)
	e := concExecutor(t, pool, 5000)
	const sql = "ANALYZE public.missing"
	id := concFinding(t, pool, "missing", sql)
	s := store.NewActionStore(pool)
	q, err := s.ProposeWithMetadata(ctx, nil, id, sql, "", "safe", store.ActionProposalMetadata{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Approve(ctx, q, 7); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `UPDATE sage.action_queue SET
 heartbeat_at=$2 WHERE id=$1`, q, time.Now().Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	n, err := e.RecoverChanges(ctx)
	c, readErr := s.Change(ctx, q)
	if err != nil || readErr != nil || n != 1 || c.Status != "indeterminate" || c.Finished == nil {
		t.Fatalf("abandoned status %+v %d %v %v", c, n, err, readErr)
	}
}

func TestRestartedBuildWaitsSixHeartbeatsAndReleasesSlot(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, "CREATE TABLE public.receipt(id int)")
	q, id := interruptedBuild(t, e)
	fresh := concExecutor(t, pool, 5000)
	if open, err := fresh.HasOpenChanges(ctx); err != nil || !open {
		t.Fatalf("missing interrupted build: %t %v", open, err)
	}
	for _, step := range []struct {
		age  time.Duration
		want int
	}{{60 * time.Second, 0}, {100 * time.Second, 1}} {
		if _, err := pool.Exec(ctx, `UPDATE sage.action_queue SET
 heartbeat_at=clock_timestamp()-$2::interval WHERE id=$1`, q.ID, step.age); err != nil {
			t.Fatal(err)
		}
		if n, err := fresh.RecoverChanges(ctx); err != nil || n != step.want {
			t.Fatalf("at age %s recovered %d, want %d: %v", step.age, n, step.want, err)
		}
	}
	checkRestartedBuild(t, e, q, id, false)
	if open, err := fresh.HasOpenChanges(ctx); err != nil || open {
		t.Fatalf("still pending: %t %v", open, err)
	}
	var held bool
	err := pool.QueryRow(ctx, `SELECT holds_change_slot FROM sage.action_queue WHERE id=$1`,
		q.ID).Scan(&held)
	if err != nil || held {
		t.Fatalf("retained change slot: %t %v", held, err)
	}
}
