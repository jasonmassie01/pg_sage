package executor

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/store"
)

// Fail a real concurrent build. Simulate loss of the sidecar between the
// backend's exit and the normal cleanup. Other invalid indexes must survive.
func TestChangeRecoveryInvalidBuild(t *testing.T) {
	for _, stop := range []bool{false, true} {
		name := "resume"
		if stop {
			name = "stop"
		}
		t.Run(name, func(t *testing.T) {
			ctx, pool := t.Context(), concDB(t)
			e := concExecutor(t, pool, 5000)
			mustExec(t, pool, ctx, "CREATE TABLE public.rc_bad(id int); INSERT INTO public.rc_bad VALUES(0)")
			_, err := pool.Exec(ctx, "CREATE INDEX CONCURRENTLY unrelated ON public.rc_bad ((id / 0))")
			if err == nil {
				t.Fatal("expected invalid unrelated index")
			}
			q := failedReceipt(t, e)
			fresh := concExecutor(t, pool, 5000)
			fresh.WithEmergencyStopCheck(func(context.Context) bool { return stop })
			if _, err = pool.Exec(ctx, `UPDATE sage.action_queue SET
 heartbeat_at=now()-interval '10 minutes' WHERE id=$1`, q); err != nil {
				t.Fatal(err)
			}
			n, err := fresh.RecoverChanges(ctx)
			if err != nil || n != 1 {
				t.Fatalf("reconciled %d: %v", n, err)
			}
			var intact, other bool
			var code, state, outcome string
			err = pool.QueryRow(ctx, `SELECT to_regclass('public.rc_failed') IS NOT NULL,
 to_regclass('public.unrelated') IS NOT NULL,q.failure_code,x.state,l.outcome
 FROM sage.action_queue q JOIN sage.execution_attempt x USING(finding_id)
 JOIN sage.action_log l ON x.action_id=l.id AND q.action_log_id=l.id
 WHERE q.id=$1 AND q.status='failed'`, q).Scan(&intact, &other, &code, &state, &outcome)
			if err != nil || intact != stop || !other || code != "restarted" ||
				state != "failed" || outcome != "failed" {
				t.Fatalf("index %v other %v code %q state %q outcome %q %v",
					intact, other, code, state, outcome, err)
			}
		})
	}
}

func failedReceipt(t *testing.T, e *Executor) int {
	t.Helper()
	ctx := store.WithChangeOwner(t.Context())
	const sql = "CREATE INDEX CONCURRENTLY rc_failed ON public.rc_bad ((id / 0))"
	const undo = "DROP INDEX CONCURRENTLY public.rc_failed"
	fid := concFinding(t, e.pool, "rc_bad", sql)
	as := store.NewActionStore(e.pool)
	q, err := as.ProposeWithMetadata(ctx, nil, fid, sql, undo, "safe",
		store.ActionProposalMetadata{ActionType: "create_index_concurrently"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := as.Approve(ctx, q, 2)
	if err != nil {
		t.Fatal(err)
	}
	ctx = context.WithValue(ctx, approvedProposalKey{}, *a)
	state := map[string]any{}
	if _, err = e.beginAttempt(ctx, int64(fid), sql, undo, state, 0, nil); err != nil {
		t.Fatal(err)
	}
	r := e.remnantRunFor(sql)
	e.watchApprovedBuild(ctx, &r, state)
	target, err := resolveBuildTarget(ctx, e.pool, sql)
	if err != nil || !target.Absent {
		t.Fatalf("target %+v %v", target, err)
	}
	w := r.watchBuild(ctx, target)
	err = ExecConcurrently(ctx, e.pool, sql, 10*time.Second, withBackendPID(func(pid uint32) {
		r.onStart(pid)
		w.started(pid)
	}))
	if oid := w.stop(); err == nil || oid <= 0 {
		t.Fatalf("failed build oid %d %v", oid, err)
	}
	return q
}
