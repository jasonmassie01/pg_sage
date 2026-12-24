//go:build integration

package producercontract

import (
	"errors"
	"github.com/jackc/pgx/v5/pgxpool"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/backendguard"
	"github.com/pg-sage/sidecar/internal/executor"
)

// The transaction and statement are real. Invented waiter observations
// must not confer authority on either request, even with a reviewed key.
func TestProducerSignalsCannotRetargetAReusedStatement(t *testing.T) {
	for _, mode := range []string{"active", "idle in transaction"} {
		t.Run(mode, func(t *testing.T) {
			db, e := plant(t)
			ctx := t.Context()
			tx, err := db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var pid int
			if err = tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
				t.Fatal(err)
			}
			var root analyzer.LockChain
			err = db.QueryRow(ctx, `SELECT pid,backend_start,query_start,state_change,xact_start,
 coalesce(query_id,0),query,application_name FROM pg_stat_activity WHERE pid=$1`, pid).
				Scan(&root.RootBlockerPID, &root.RootBlockerBackendStart, &root.RootBlockerSince,
					&root.StateChange, &root.TransactionStart, &root.RootBlockerQueryID, &root.RootBlockerQuery,
					&root.RootBlockerApp)
			if err != nil {
				t.Fatal(err)
			}
			root.RootBlockerState = mode
			root.MaySignal = true
			root.TotalBlocked = 1
			root.WaiterPID = 2147483003
			root.WaiterStart = root.RootBlockerSince
			root.OldestWaitSince = time.Now().Add(-2 * time.Minute)
			f := analyzer.ContractSignal(root)
			expected := "cancel_backend"
			if mode != "active" {
				expected = "terminate_backend"
			}
			if kind := executor.ActionTypeForSQL(f.RecommendedSQL); kind != expected {
				t.Fatalf("statement %s classified as %s", f.RecommendedSQL, kind)
			}
			failStale := func() {
				var actual int
				if err := tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&actual); err != nil || actual != pid {
					t.Fatal("lost session", err)
				}
			}
			failStale()
			reviewedSignalRefused(t, db, e, f)
			failStale()
		})
	}
}

func reviewedSignalRefused(t *testing.T, db *pgxpool.Pool, e *executor.Executor, f analyzer.Finding) {
	t.Helper()
	e.WithDatabaseName("shop")
	gen, _ := f.Detail["signal_generation"].(string)
	if gen == "" || f.RollbackSQL != "" {
		t.Fatal("unbound signal", f)
	}
	if err := executor.ValidateExecutorSQL(f.RecommendedSQL); err != nil {
		t.Fatal(err)
	}
	id := save(t, db, f, f.RecommendedSQL, "")
	ctx := executor.WithReviewedSignalGeneration(t.Context(), gen)
	action, err := e.ExecuteFinding(ctx, id, f.RecommendedSQL, "", nil)
	if action != 0 || !errors.Is(err, executor.ErrBackendApprovalRequired) {
		t.Fatal(action, err)
	}
	user := 1
	action, err = e.ExecuteFinding(ctx, id, f.RecommendedSQL, "", &user)
	if !errors.Is(err, executor.ErrBackendEvidenceStale) {
		t.Fatal("stale identity accepted", action, err)
	}
}

// The identified backend exists in the correct database. The downstream
// waiter does not, so neither an old review nor an approval can end it.
func TestProducerLockOfferRequiresThePinnedWaiter(t *testing.T) {
	db, e := plant(t)
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var pid int
	if err := tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	var b analyzer.LockChain
	var w backendguard.LockWitness
	err = db.QueryRow(ctx, `SELECT pid,backend_start,query_start,state_change,xact_start,
 COALESCE(query_id,0),query,application_name,usesysid,usename,datid,state
 FROM pg_stat_activity WHERE pid=$1`, pid).Scan(&b.RootBlockerPID, &b.RootBlockerBackendStart,
		&b.RootBlockerSince, &b.StateChange, &b.TransactionStart, &b.RootBlockerQueryID,
		&b.RootBlockerQuery, &b.RootBlockerApp, &w.RoleID, &w.Role, &w.DatabaseID, &b.RootBlockerState)
	if err != nil || b.RootBlockerState != "idle in transaction" {
		t.Fatal(err, b.RootBlockerState)
	}
	b.MaySignal, b.TotalBlocked, b.WaiterPID = true, 1, 2147483003
	b.OldestWaitSince, b.WaiterStart = b.RootBlockerSince, b.RootBlockerSince
	w.WaiterPID, w.WaiterStart = b.WaiterPID, b.WaiterStart
	w.WaiterQuery, w.WaitSince = b.WaiterStart, b.WaiterStart
	f := analyzer.ContractLockOffer(b, w)
	if kind := executor.ActionTypeForSQL(f.RecommendedSQL); kind != "terminate_backend" {
		t.Fatalf("lock offer %q classified as %q", f.RecommendedSQL, kind)
	}
	reviewedSignalRefused(t, db, e, f)
	var alive int
	if err := tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&alive); err != nil || pid != alive {
		t.Fatalf("backend %d lost: %d %v", pid, alive, err)
	}
}
