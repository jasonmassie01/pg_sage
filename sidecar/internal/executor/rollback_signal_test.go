package executor

import (
	"context"
	"strings"
	"testing"
	"time"
)

// No live sessions are targeted. The only statement runner below is an
// instrumented test double. In the DB case we load a record without running it.
func TestSignalRollbackIneligible(t *testing.T) {
	for _, sql := range []string{"SELECT pg_cancel_backend(4242)",
		"  SeLeCt  PG_TERMINATE_BACKEND ( 4242 );  "} {
		t.Run(sql, func(t *testing.T) {
			t.Parallel()
			r := RollbackReview{ID: 1, At: time.Now(), Kind: "create_index_concurrently",
				SQL: "CREATE INDEX CONCURRENTLY i ON public.t (id)", Reverse: sql, Outcome: "success"}
			statement, tier, why := r.Preview()
			if statement != "" || tier != "" || !strings.Contains(why, "session") ||
				strings.Contains(why, "4242") {
				t.Errorf("unsafe preview %q, tier %q, explanation %q", statement, tier, why)
			}
			if _, allowed := rollbackContractFor(r.SQL, sql); allowed {
				t.Error("a signal was classified as a recovery contract")
			}
			acquired, ran := 0, 0
			cfg := RollbackMonitorConfig{
				Acquire: func(context.Context) (func(), error) {
					acquired++
					return func() {}, nil
				},
				execRollback: func(context.Context, string, time.Duration, ...DDLOption) error {
					ran++
					return nil
				},
			}
			reason, err := executeRollbackSQL(context.Background(), nil, sql, cfg)
			if err == nil || !strings.Contains(err.Error(), "session") ||
				strings.Contains(err.Error(), "4242") || reason != "" || acquired != 0 || ran != 0 {
				t.Fatalf("recovery %q (%v) slots %d, executions %d", reason, err, acquired, ran)
			}
		})
	}
}

func TestSignalRollbackStoredRow(t *testing.T) {
	pool, ctx := requireDB(t)
	e := stuckExecutor(t, pool)
	id := insertStuckRollback(t, ctx, pool, "create_index",
		"SELECT pg_cancel_backend(4242)", time.Minute)
	setOutcome(t, ctx, e, id, "success", "")
	stmt, err := e.loadRollbackSQL(ctx, id)
	if stmt != "" || err == nil || !strings.Contains(err.Error(), "session") ||
		strings.Contains(err.Error(), "4242") {
		t.Errorf("manual recovery exposed SQL %q (%v)", stmt, err)
	}
	err = recoveryGuard(ctx, pool, id, "SELECT pg_cancel_backend(4242)")
	if err == nil || !strings.Contains(err.Error(), "session") {
		t.Errorf("recovery guard missing at claim: %v", err)
	}
	if outcome, _ := actionOutcomeFor(t, pool, id); outcome != "success" {
		t.Fatalf("claim changed original outcome to %q", outcome)
	}
}

func TestSignalRollbackValidNames(t *testing.T) {
	for _, name := range []string{"pg_cancel_backend", "pg_terminate_backend", "orders"} {
		stmt := "DROP INDEX CONCURRENTLY public." + name
		got, ok := rollbackContractFor("CREATE INDEX CONCURRENTLY "+name+" ON public.t (id)", stmt)
		if !ok || got.ActionType != "drop_unused_index" {
			t.Errorf("ordinary index %s lost its contract: %t %s", name, ok, got.ActionType)
		}
	}
}

func TestSignalRollbackMonitorRefusesBeforeQueue(t *testing.T) {
	pool, ctx := requireDB(t)
	e := stuckExecutor(t, pool)
	const sql = "SELECT pg_terminate_backend(4242)"
	id := insertStuckRollback(t, ctx, pool, "create_index", sql, time.Minute)
	setOutcome(t, ctx, e, id, "monitoring", "")
	cfg := RollbackMonitorConfig{
		Acquire: func(context.Context) (func(), error) {
			t.Fatal("invalid recovery took a slot")
			return nil, context.Canceled
		},
		QueueRevert: func(context.Context, int64, string, RollbackVerdict) {
			t.Fatal("invalid recovery offered as a manual command")
		},
	}
	rollbackRegressedAction(ctx, pool, id, sql, cfg, nopLog)
	var outcome, reason string
	err := pool.QueryRow(ctx, `SELECT outcome, rollback_reason FROM sage.action_log
		WHERE id = $1`, id).Scan(&outcome, &reason)
	if err != nil || outcome != "rollback_skipped" || !strings.Contains(reason, "session") ||
		strings.Contains(reason, "4242") {
		t.Fatalf("unexpected result %q %q (%v)", outcome, reason, err)
	}
}

func TestSignalRollbackLimits(t *testing.T) {
	// Statement syntax and absent inputs remain the normal validator's job.
	for _, text := range []string{"", "ANALYZE public.pg_cancel_backend", "SELECT foo(0)"} {
		if err := RejectSignalRollback(text); err != nil {
			t.Errorf("incorrect signal classification for %q: %v", text, err)
		}
	}
	for _, text := range []string{"SELECT pg_terminate_backend(0)", "SELECT pg_cancel_backend(1)",
		"SELECT pg_cancel_backend(999999999999999999999)"} {
		if err := RejectSignalRollback(text); err == nil || !strings.Contains(err.Error(), "session") {
			t.Errorf("signal-shaped inverse lacks a targeted refusal: %q %v", text, err)
		}
	}
}
