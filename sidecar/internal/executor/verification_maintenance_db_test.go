package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/verify"
)

// Phase 1.3 integration tests for maintenance actions: VACUUM and VACUUM
// FREEZE are judged by the table metric they were predicted to move.

// VACUUM is verified by the dead tuples it was predicted to remove, not
// marked successful the moment it returns. VACUUM removes them only past
// the cluster's horizon, so the test holds the exclusive server: on the
// shared one, PostgreSQL 14 counts a backend still logging in to any
// database in this database's horizon, with a snapshot reaching back to
// the oldest transaction running there, and no wait can stop a login that
// starts just before the VACUUM (CI, PG14: 3000 dead tuples 30 s after it).
func TestOutcome_VacuumVerifiedByDeadTuples(t *testing.T) {
	pool, ctx := exclusiveDB(t, "a VACUUM removes deleted rows only past the cluster's "+
		"horizon, which a PostgreSQL 14 login to any database holds back")
	table := fmt.Sprintf("vo_vac_%d", time.Now().UnixNano())
	// Only the VACUUM under test may clear the measured backlog during the horizon wait.
	if _, err := pool.Exec(ctx, "CREATE TABLE public."+table+" WITH (autovacuum_enabled=false)"+
		" AS SELECT g AS a FROM generate_series(1, 4000) g"); err != nil {
		t.Fatalf("create table: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS public."+table)
	})
	deleteAndFlush(t, ctx, pool, "public."+table, "a > 1000")
	// VACUUM removes the deleted rows only once no snapshot predates the
	// DELETE; even on the exclusive server, autovacuum or one of this
	// test's own sessions can still hold one.
	waitHorizonPastNow(t, ctx, pool)
	exec := New(pool, config.DefaultConfig(), time.Time{}, nopLog)
	sql := "VACUUM public." + table
	before := map[string]any{}
	p := exec.predictAction(ctx, sql, nil, before)
	if p.Baseline == nil {
		t.Fatal("vacuum prediction has no dead tuple baseline")
	}
	if *p.Baseline < 1000 {
		t.Fatalf("vacuum baseline = %v dead tuples, want at least 1000", *p.Baseline)
	}
	raw, _ := json.Marshal(before)
	id := insertVerifiedAction(t, pool, verifiedActionRow{sql: sql, before: string(raw),
		executedAt: time.Now().UTC()})
	_, vacuums, err := vacuumStats(ctx, pool, table)
	if err != nil {
		t.Fatalf("read vacuum count: %v", err)
	}
	report := vacuumVerbose(t, ctx, pool, table)
	// PostgreSQL 14's collector applies VACUUM's report asynchronously (and
	// may drop it); on a loaded runner that outlasts the verifier's settle.
	waitVacuumReported(t, ctx, pool, table, 1000, vacuums, report)

	exec.verifyImmediate(ctx, id)

	got := storedOutcome(t, pool, id)
	if got.Verdict != verify.OutcomeImproved || got.Observed.ChangePct == nil ||
		*got.Observed.ChangePct > -50 {
		t.Fatalf("vacuum outcome = %+v, want improved with dead tuples removed", got)
	}
	if outcome, _ := actionOutcomeFor(t, pool, id); outcome != "success" {
		t.Fatalf("action outcome = %q, want success", outcome)
	}
}

// deleteAndFlush deletes the rows of table (schema-qualified) that match
// where, in one session, and returns once the statistics show at least
// 1000 dead tuples on table: the precondition of a VACUUM judged by its
// dead tuples. The deleting session reports them itself
// (testdb.ReportStats). PostgreSQL 14 sends a session's counts only as a
// statement ends at least 500 ms after its last report, never while the
// session idles, so polling through the pool's other sessions could wait
// forever (CI, PG14: "dead tuples on vp_unreported_t never reached the
// statistics"). If PG14's collector dropped the report, the deleted rows
// are never counted: ANALYZE then counts the table's dead row versions
// afresh (every page of these small tables) and reports the count. Only
// the precondition is rebuilt; nothing under test runs twice.
func deleteAndFlush(t *testing.T, ctx context.Context, pool *pgxpool.Pool, table,
	where string) {
	t.Helper()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	sql := "DELETE FROM " + table + " WHERE " + where
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if err := testdb.ReportStats(ctx, conn.Conn(), `SELECT COALESCE(n_dead_tup, 0) >= 1000
		FROM pg_stat_user_tables WHERE relid = to_regclass($1)`, "ANALYZE "+table,
		table); err != nil {
		t.Fatalf("dead tuples on %s never reached the statistics: %v", table, err)
	}
}

// horizonPastNowSQL is true when nothing VACUUM must respect reaches back
// to the transaction id $1: this database's snapshots, replication slots,
// prepared transactions, every session's XID (a writer idle in its
// transaction holds no snapshot, only its XID), and any backend still
// starting, which holds its virtualxid lock before pg_stat_activity lists
// it (PostgreSQL 14 counts it in every database's horizon).
const horizonPastNowSQL = `WITH n AS (SELECT age(($1::bigint % 4294967296)::text::xid) AS a)
	SELECT NOT EXISTS (SELECT 1 FROM pg_stat_activity x, n
		WHERE x.pid <> pg_backend_pid()
		  AND (age(x.backend_xid) >= n.a
		    OR (age(x.backend_xmin) >= n.a
		      AND (x.datname = current_database() OR x.datname IS NULL))))
	AND NOT EXISTS (SELECT 1 FROM pg_locks l
		WHERE l.locktype = 'virtualxid' AND l.pid <> pg_backend_pid()
		  AND NOT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.pid = l.pid))
	AND NOT EXISTS (SELECT 1 FROM pg_replication_slots s, n
		WHERE s.xmin IS NOT NULL AND age(s.xmin) >= n.a)
	AND NOT EXISTS (SELECT 1 FROM pg_prepared_xacts p, n
		WHERE age(p.transaction) >= n.a)`

// waitHorizonPastNow waits until horizonPastNowSQL holds for a transaction
// started now, so rows deleted before it are removable.
func waitHorizonPastNow(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	var now string
	if err := pool.QueryRow(ctx, "SELECT txid_current()::text").Scan(&now); err != nil {
		t.Fatalf("read the current xid: %v", err)
	}
	for i := 0; i < 240; i++ {
		var clear bool
		if err := pool.QueryRow(ctx, horizonPastNowSQL, now).Scan(&clear); err != nil {
			t.Fatalf("read the xmin horizon: %v", err)
		}
		if clear {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("the xmin horizon stayed behind xid %s for 60 s; holders:\n%s", now,
		horizonHolders(ctx, pool))
}

// VACUUM (FREEZE) is judged by the relfrozenxid age it was run to
// advance, not by dead tuples (a freshly loaded table has none). The age
// counts the whole cluster's XIDs and the freeze stops at the cluster's
// horizon, so the test runs on the exclusive server: on the shared one
// other packages burn XIDs by the ten thousand, and on PostgreSQL 14
// their open transactions reach this database's horizon through every
// backend still authenticating (CI, PG14: 231 -> 196, neutral).
func TestOutcome_VacuumFreezeVerifiedByXIDAge(t *testing.T) {
	pool, ctx := exclusiveDB(t, "a freeze's relfrozenxid age counts the cluster's XIDs "+
		"and stops at the cluster's horizon")
	table := fmt.Sprintf("vo_frz_%d", time.Now().UnixNano())
	for _, sql := range []string{"CREATE TABLE public." + table + " (a int)",
		"INSERT INTO public." + table + " SELECT generate_series(1, 100)"} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// Age the table: right after creation its relfrozenxid age is ~5, so a
	// freeze can only move it by a few and is judged "barely moved" (CI on
	// PR #120: 5 -> 4, neutral). Each statement is its own transaction.
	for i := 0; i < 200; i++ {
		if _, err := pool.Exec(ctx, "SELECT txid_current()"); err != nil {
			t.Fatalf("consume xid: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS public."+table)
	})
	exec := New(pool, config.DefaultConfig(), time.Time{}, nopLog)
	sql := "VACUUM (FREEZE) public." + table
	before := map[string]any{}
	p := exec.predictAction(ctx, sql, nil, before)
	if p.Metric != verify.MetricFrozenXIDAge || p.Baseline == nil || *p.Baseline < 1 {
		t.Fatalf("freeze prediction = %+v, want a relfrozenxid age baseline", p)
	}
	raw, _ := json.Marshal(before)
	id := insertVerifiedAction(t, pool, verifiedActionRow{sql: sql, before: string(raw),
		executedAt: time.Now().UTC()})
	waitXminHorizonPast(t, ctx, pool, "public."+table)
	if _, err := pool.Exec(ctx, sql); err != nil {
		t.Fatalf("vacuum freeze: %v", err)
	}

	exec.verifyImmediate(ctx, id)

	got := storedOutcome(t, pool, id)
	if got.Verdict != verify.OutcomeImproved || got.Observed.Metric != verify.MetricFrozenXIDAge {
		t.Fatalf("freeze outcome = %+v, want improved on relfrozenxid age; holders:\n%s", got,
			horizonHolders(ctx, pool))
	}
}

// xminHorizonClearSQL is true when nothing VACUUM (FREEZE) on table ($1)
// must respect is older than a third of the table's relfrozenxid age:
// this database's snapshots, replication slots, prepared transactions,
// and every session's XID (a writer idle in its transaction holds no
// snapshot, only its XID). A backend that pg_stat_activity does not list
// yet but whose transaction holds its virtualxid lock is still starting:
// PostgreSQL 14 counts it in every database's horizon while it
// authenticates, with a snapshot that reaches back to the oldest XID
// running in any database.
const xminHorizonClearSQL = `WITH c AS (SELECT age(relfrozenxid) / 3 AS limit_age
		FROM pg_class WHERE oid = to_regclass($1))
	SELECT NOT EXISTS (SELECT 1 FROM pg_stat_activity a, c
		WHERE a.pid <> pg_backend_pid()
		  AND (age(a.backend_xid) >= c.limit_age
		    OR (age(a.backend_xmin) >= c.limit_age
		      AND (a.datname = current_database() OR a.datname IS NULL))))
	AND NOT EXISTS (SELECT 1 FROM pg_locks l
		WHERE l.locktype = 'virtualxid' AND l.pid <> pg_backend_pid()
		  AND NOT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.pid = l.pid))
	AND NOT EXISTS (SELECT 1 FROM pg_replication_slots s, c
		WHERE s.xmin IS NOT NULL AND age(s.xmin) >= c.limit_age)
	AND NOT EXISTS (SELECT 1 FROM pg_prepared_xacts p, c
		WHERE age(p.transaction) >= c.limit_age)`

// waitXminHorizonPast waits until xminHorizonClearSQL holds for table, so
// the freeze can move the age by more than the half the verdict needs. A
// snapshot taken just after the table was created pins relfrozenxid (CI on
// PR #126, PG14: 224 -> 225, neutral).
func waitXminHorizonPast(t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	table string) {
	t.Helper()
	for i := 0; i < 240; i++ {
		var clear bool
		if err := pool.QueryRow(ctx, xminHorizonClearSQL, table).Scan(&clear); err != nil {
			t.Fatalf("read the xmin horizon: %v", err)
		}
		if clear {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("the horizon of %s stayed held for 60 s; holders:\n%s", table,
		horizonHolders(ctx, pool))
}
