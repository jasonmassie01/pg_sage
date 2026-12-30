package sre

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/sre/probes"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// The investigator's safe EXPLAIN (roadmap 2.1): the model names a
// statement by its pg_stat_statements queryid, never by SQL. Only a
// single read statement is explained, plan-only (no ANALYZE ever, so the
// statement never runs), in a read-only transaction under the probe
// timeouts; the evidence carries plan node shapes, never query text.
// A normalized statement ($n parameters) gets its generic plan, never a
// plan for constant NULLs (the plan must still read the table).

func explainTable(t *testing.T, ctx context.Context, pool *pgxpool.Pool) string {
	t.Helper()
	name := fmt.Sprintf("sre_explain_%d", time.Now().UnixNano()%1_000_000_000)
	if _, err := pool.Exec(ctx, "CREATE TABLE "+name+
		" (id int PRIMARY KEY, v text)"); err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP TABLE "+name) })
	if _, err := pool.Exec(ctx, "INSERT INTO "+name+
		" SELECT g, 'v' || g FROM generate_series(1, 50) g"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	return name
}

// statementSnapshot reads the ID and normalized text in one row, as a
// collector snapshot does. A later lookup after role, lock or pool setup
// could lose the row to eviction or a reset on the shared test server.
func statementSnapshot(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql, marker string,
	args ...any) (int64, StatementTexts) {
	t.Helper()
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("run %q: %v", sql, err)
	}
	var id int64
	var text string
	err := pool.QueryRow(ctx, `SELECT queryid, query FROM pg_stat_statements
		WHERE query LIKE $1 AND dbid = (SELECT oid FROM pg_database
		WHERE datname = current_database()) ORDER BY calls DESC LIMIT 1`,
		"%"+marker+"%").Scan(&id, &text)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("pg_stat_statements does not hold %q (reset or not preloaded)", marker)
	}
	if err != nil {
		t.Fatalf("queryid: %v", err)
	}
	return id, func(want int64) (string, bool) {
		if want != id {
			return "", false
		}
		return text, true
	}
}

// A long wait can remove the original entry from pg_stat_statements.
// Repeat the fixture's SELECT at handoff, without replacing the snapshot,
// retrying the explainer or bypassing its live query-ID check.
func refreshExplainRead(t *testing.T, ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, query string, key int) {
	t.Helper()
	var value string
	want := fmt.Sprintf("v%d", key)
	if err := db.QueryRow(ctx, query, key).Scan(&value); err != nil || value != want {
		t.Errorf("fixture read at handoff = %q, %v, want %q", value, err, want)
	}
}

// newExplainer explains pool's statements on a runner of its own.
func newExplainer(pool *pgxpool.Pool, texts StatementTexts) *StatementExplainer {
	return NewStatementExplainer(probes.NewRunner(pool, probes.Catalog(), nil), texts)
}

func TestStatementExplainer_ExplainsAReadStatementPlanOnly(t *testing.T) {
	_, pool, ctx := liveStore(t, DefaultLimits())
	tbl := explainTable(t, ctx, pool)
	id, texts := statementSnapshot(t, ctx, pool, "SELECT v FROM "+tbl+" WHERE v LIKE 'v1%'",
		"FROM "+tbl+" WHERE v LIKE")
	res := newExplainer(pool, texts).ExplainStatement(ctx, id)
	if res.Status != probes.StatusOK || res.ProbeID != ExplainProbeID || len(res.Rows) == 0 {
		t.Fatalf("explain = %+v", res)
	}
	found := false
	for _, row := range res.Rows {
		for _, k := range []string{"actual_rows", "actual_total_time", "query", "filter"} {
			if _, ok := row[k]; ok {
				t.Fatalf("plan row carries %q: %+v (ANALYZE or text leaked)", k, row)
			}
		}
		found = found || row["relation"] == tbl
	}
	if !found {
		t.Fatalf("no plan node reads %s: %+v", tbl, res.Rows)
	}
}

// The explainer rechecks the ID on every call. Eviction by another database
// after the snapshot would exercise the unknown-statement path instead.
func explainSnapshotPool(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	dsn := testdb.Exclusive(t, "keep the statement visible across pg_stat_statements reads")
	_, pool, ctx := liveStoreOn(t, DefaultLimits(), dsn)
	return pool, ctx
}

func TestStatementExplainer_RefusesWritesAndNeverRunsThem(t *testing.T) {
	pool, ctx := explainSnapshotPool(t)
	tbl := explainTable(t, ctx, pool)
	id, texts := statementSnapshot(t, ctx, pool, "DELETE FROM "+tbl+" WHERE id = 999999",
		"DELETE FROM "+tbl)
	res := newExplainer(pool, texts).ExplainStatement(ctx, id)
	if res.Status != probes.StatusUnsupported || res.Reason != ReasonNotReadStatement ||
		len(res.Rows) != 0 {
		t.Fatalf("explain of a DELETE = %+v, want unsupported %s", res,
			ReasonNotReadStatement)
	}
	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+tbl).Scan(&n); err != nil || n != 50 {
		t.Fatalf("rows after = %d (%v), want 50", n, err)
	}
}

func TestStatementExplainer_UnknownAndInvalidQueryIDs(t *testing.T) {
	_, pool, ctx := liveStore(t, DefaultLimits())
	ex := newExplainer(pool, nil)
	if res := ex.ExplainStatement(ctx, 0); res.Status != probes.StatusError ||
		res.Reason != "invalid_args" {
		t.Fatalf("queryid 0 = %+v", res)
	}
	res := ex.ExplainStatement(ctx, 7_777_777_777_777)
	if res.Status != probes.StatusEmpty || res.Reason != ReasonUnknownStatement {
		t.Fatalf("unknown queryid = %+v", res)
	}
	var nilEx *StatementExplainer
	if res := nilEx.ExplainStatement(ctx, 1); res.Status != probes.StatusError {
		t.Fatalf("nil explainer = %+v", res)
	}
}

// The snapshot can outlive its live query ID. A missing statement remains
// unknown until the application actually issues the same read again.
func TestStatementExplainer_StaleSnapshotDoesNotAuthorizeAPlan(t *testing.T) {
	_, pool, ctx := liveStore(t, DefaultLimits())
	tbl := explainTable(t, ctx, pool)
	query := "SELECT v FROM " + tbl + " WHERE id = $1"
	id, texts := statementSnapshot(t, ctx, pool, query, "FROM "+tbl+" WHERE id", 11)
	if text, ok := texts(id); id == 0 || !ok || !strings.Contains(text, tbl) {
		t.Fatalf("missing fixture statement for %s", tbl)
	}
	if _, ok := texts(id ^ 1); ok {
		t.Fatal("snapshot returned text for a different query ID")
	}
	// Remove only this fixture's entry for this role and database.
	_, err := pool.Exec(ctx, `SELECT pg_stat_statements_reset(
		(SELECT oid FROM pg_roles WHERE rolname = current_user),
		(SELECT oid FROM pg_database WHERE datname = current_database()), $1::bigint)`, id)
	if err != nil {
		t.Fatalf("reset fixture statement: %v", err)
	}
	ex := newExplainer(pool, texts)
	res := ex.ExplainStatement(ctx, id)
	if res.Status != probes.StatusEmpty || res.Reason != ReasonUnknownStatement || len(res.Rows) != 0 {
		t.Fatalf("stale snapshot = %+v, want unknown statement without a plan", res)
	}
	refreshExplainRead(t, ctx, pool, query, 11)
	res = ex.ExplainStatement(ctx, id)
	found := false
	for _, row := range res.Rows {
		found = found || row["relation"] == tbl
	}
	if res.Status != probes.StatusOK || !found {
		t.Fatalf("fresh statement = %+v, want a plan for %s", res, tbl)
	}
}

// The plan-only EXPLAIN runs under the probe statement timeout: an
// IMMUTABLE function is folded while planning, so its pg_sleep runs at
// plan time and the server cancels it. (This replaces a test that only
// passed a canceled context and never reached the server.)
func TestStatementExplainer_IsBoundedByTheProbeTimeout(t *testing.T) {
	_, pool, ctx := liveStore(t, DefaultLimits())
	tbl := explainTable(t, ctx, pool)
	fn := tbl + "_slow"
	if _, err := pool.Exec(ctx, "CREATE FUNCTION "+fn+`() RETURNS int LANGUAGE plpgsql
		IMMUTABLE AS $$ BEGIN PERFORM pg_sleep(1.5); RETURN 1; END $$`); err != nil {
		t.Fatalf("create function: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP FUNCTION "+fn+"()") })
	id, texts := statementSnapshot(t, ctx, pool, "SELECT v FROM "+tbl+" WHERE id = "+fn+"()",
		"WHERE id = "+fn)
	start := time.Now()
	res := newExplainer(pool, texts).ExplainStatement(ctx, id)
	took := time.Since(start)
	if res.Status != probes.StatusError || res.Reason != "statement_timeout" ||
		len(res.Rows) != 0 {
		t.Fatalf("explain of a 1.5 s plan = %+v, want error statement_timeout", res)
	}
	if limit := probes.MaxStatementTimeout + time.Second; took >= limit {
		t.Fatalf("explain took %s, want under %s", took, limit)
	}
}

func TestInvestigator_ExplainToolStoresPlanEvidence(t *testing.T) {
	st, pool, ctx := liveStore(t, budgetLimits())
	tbl := explainTable(t, ctx, pool)
	query := "SELECT v FROM " + tbl + " WHERE id = $1"
	id, texts := statementSnapshot(t, ctx, pool, query, "FROM "+tbl+" WHERE id", 7)
	m := newFakeModel(t,
		callTool(ToolExplain, func(string) string {
			refreshExplainRead(t, ctx, pool, query, 7)
			return fmt.Sprintf(`{"queryid":%d}`, id)
		}),
		submitFixed(invFinal{Outcome: "inconclusive"}))
	c, _ := investigatorCoordinator(t, ctx, st, idleChainRunner(), m.client(),
		invOptions{config: InvestigatorConfig{Explainer: newExplainer(pool, texts)}})
	inv := startAndRun(t, ctx, c, Trigger{CaseID: "operator:explain", Kind: TriggerOperator,
		Subject: "slow lookup"})
	steps := stepsOf(transcriptOf(t, inv), ToolExplain)
	if len(steps) != 1 || steps[0].EvidenceID == "" || steps[0].Status != "ok" {
		t.Fatalf("explain steps = %+v", steps)
	}
	ev := evidenceByID(t, st, inv)[steps[0].EvidenceID]
	if ev.ProbeID != string(ExplainProbeID) || strings.Contains(string(ev.Payload), "SELECT") {
		t.Fatalf("explain evidence = %s %s", ev.ProbeID, ev.Payload)
	}
}
