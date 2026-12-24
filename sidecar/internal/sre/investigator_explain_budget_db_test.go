package sre

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// sre-07 review: the statement budget starts once the explainer holds a
// connection, and only a 42501 from PREPARE or EXPLAIN is missing_select.

func TestStatementExplainer_StatementBudgetStartsAfterThePoolWait(t *testing.T) {
	_, pool, ctx := liveStore(t, DefaultLimits())
	tbl := explainTable(t, ctx, pool)
	query := "SELECT v FROM " + tbl + " WHERE id = $1"
	id := statementID(t, ctx, pool, query, "FROM "+tbl+" WHERE id", 9)
	texts := cachedTexts(t, ctx, pool, id)
	cfg := pool.Config().Copy()
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer one.Close()
	busy, err := one.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	// Held longer than the whole 1.5 s statement budget, well inside the
	// acquire budget: a shared budget would expire before the statement.
	hold := probes.MaxStatementTimeout + 1500*time.Millisecond
	ex := newExplainer(one, texts)
	before := one.Stat().EmptyAcquireCount()
	start := time.Now()
	go func() {
		defer busy.Release()
		time.Sleep(hold)
		// Eviction or a cluster-wide reset can remove the one-call entry
		// during the wait. Have the holder run the same read at handoff.
		// The explainer still has to confirm the live ID before using texts.
		var value string
		if err := busy.QueryRow(ctx, query, 9).Scan(&value); err != nil || value != "v9" {
			t.Errorf("holder read at handoff = %q, %v, want v9", value, err)
		}
	}()
	res := ex.ExplainStatement(ctx, id)
	waited := time.Since(start)
	if res.Status != probes.StatusOK || len(res.Rows) == 0 {
		t.Fatalf("explain after a %s pool wait = %+v, want ok with plan rows", hold, res)
	}
	if waited < hold {
		t.Fatalf("explain returned after %s, before the connection was free (%s)",
			waited, hold)
	}
	if one.Stat().EmptyAcquireCount() <= before {
		t.Fatal("explainer never waited for the pool's only connection")
	}
}

func TestStatementExplainer_NoConnectIsNotMissingSelect(t *testing.T) {
	_, pool, ctx := liveStore(t, DefaultLimits())
	tbl := explainTable(t, ctx, pool)
	id := statementID(t, ctx, pool, "SELECT v FROM "+tbl+" WHERE id = $1",
		"FROM "+tbl+" WHERE id", 10)
	db, role := tbl+"_noconn", tbl+"_noconn_r"
	password := fmt.Sprintf("pw-%d", time.Now().UnixNano())
	for i, sql := range []string{"CREATE DATABASE " + db,
		"REVOKE CONNECT ON DATABASE " + db + " FROM PUBLIC",
		"CREATE ROLE " + role + " LOGIN PASSWORD '" + password + "' IN ROLE pg_monitor"} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("set up denied connection, step %d: %v", i+1, err)
		}
	}
	cfg := pool.Config().Copy()
	cfg.ConnConfig.Database = db
	cfg.ConnConfig.User, cfg.ConnConfig.Password = role, password
	denied, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pool as %s: %v", role, err)
	}
	t.Cleanup(func() {
		denied.Close()
		bg := context.Background()
		_, _ = pool.Exec(bg, "DROP DATABASE "+db)
		_, _ = pool.Exec(bg, "DROP ROLE "+role)
	})
	// CONNECT is denied before any cache lookup. A delayed second read of
	// pg_stat_statements can lose the entry to eviction during database setup.
	unreachable := func(int64) (string, bool) {
		t.Error("read statement text before acquiring a connection")
		return "", false
	}
	res := newExplainer(denied, unreachable).ExplainStatement(ctx, id)
	if res.Status != probes.StatusNoPrivilege || res.Reason != "insufficient_privilege" ||
		res.Phase != probes.PhasePoolAcquire || len(res.Rows) != 0 {
		t.Fatalf("explain without CONNECT = %+v, want no_privilege "+
			"insufficient_privilege in %s", res, probes.PhasePoolAcquire)
	}
}
