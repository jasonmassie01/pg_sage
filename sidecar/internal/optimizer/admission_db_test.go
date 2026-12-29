package optimizer

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// indexes-02 on real PostgreSQL: the write rate comes from the table's own
// counters, and a write-heavy table's candidate reaches HypoPG.

func admitDBPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), testdb.CreateDatabase(t, "admit_isolated"))
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS admit_gate CASCADE;
		CREATE SCHEMA admit_gate`); err != nil {
		t.Fatalf("schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP SCHEMA IF EXISTS admit_gate CASCADE")
	})
	return pool
}

// tableCounters waits until admit_gate.<table>'s pg_stat_user_tables row
// satisfies ready and returns it as the collector reads it. The pool's
// sessions report their counts first (testdb.FlushIdleSessions):
// PostgreSQL 14 sends a session's counts only as a statement ends 500 ms
// or more after its last report, never while it idles in the pool.
func tableCounters(t *testing.T, pool *pgxpool.Pool, table string,
	ready func(collector.TableStats) bool) collector.TableStats {
	t.Helper()
	if err := testdb.FlushIdleSessions(context.Background(), pool); err != nil {
		t.Fatalf("report the workload's statistics: %v", err)
	}
	ts := collector.TableStats{SchemaName: "admit_gate", RelName: table}
	deadline := time.Now().Add(15 * time.Second)
	for {
		conn, err := pool.Acquire(context.Background())
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		err = conn.QueryRow(context.Background(), `SELECT seq_scan,
			coalesce(seq_tup_read, 0), coalesce(idx_scan, 0), coalesce(idx_tup_fetch, 0),
			n_tup_ins, n_tup_upd, n_tup_del, n_tup_hot_upd, n_live_tup
			FROM pg_stat_user_tables WHERE schemaname = 'admit_gate' AND relname = $1`,
			table).Scan(&ts.SeqScan, &ts.SeqTupRead, &ts.IdxScan, &ts.IdxTupFetch,
			&ts.NTupIns, &ts.NTupUpd, &ts.NTupDel, &ts.NTupHotUpd, &ts.NLiveTup)
		conn.Release()
		if err != nil && err != pgx.ErrNoRows {
			t.Fatalf("read counters: %v", err)
		}
		if ready(ts) {
			return ts
		}
		if time.Now().After(deadline) {
			t.Fatalf("statistics of %s never settled: %+v", table, ts)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// A table loaded by COPY and then read by key many tuples at a time is
// not oltp_write: each index scan returns 100 entries. The old ratio (rows
// written over scans plus rows written) read it as 96% writes.
func TestTableContext_CopyLoadedKeyReadTableIsNotOLTPWrite(t *testing.T) {
	checkLoadedReads(t, false)
}

func TestTableContext_VacuumedKeyReads(t *testing.T) {
	checkLoadedReads(t, true)
}

func checkLoadedReads(t *testing.T, vacuum bool) {
	t.Helper()
	pool := admitDBPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `CREATE TABLE admit_gate.events (id int, k int,
		payload text); CREATE INDEX events_k ON admit_gate.events (k)`); err != nil {
		t.Fatalf("table: %v", err)
	}
	rows := make([][]any, 50000)
	for i := range rows {
		rows[i] = []any{i, i % 500, "x"}
	}
	if _, err := pool.CopyFrom(ctx, pgx.Identifier{"admit_gate", "events"},
		[]string{"id", "k", "payload"}, pgx.CopyFromRows(rows)); err != nil {
		t.Fatalf("copy: %v", err)
	}
	if vacuum {
		if _, err := pool.Exec(ctx, `VACUUM admit_gate.events`); err != nil {
			t.Fatalf("vacuum before reads: %v", err)
		}
	}
	if _, err := pool.Exec(ctx, `ANALYZE admit_gate.events;
		SET enable_seqscan = off; SET enable_bitmapscan = off;
		DO $$ BEGIN FOR i IN 1..2000 LOOP
			PERFORM count(*) FROM admit_gate.events WHERE k = i % 500;
		END LOOP; END $$;
		RESET enable_seqscan; RESET enable_bitmapscan`); err != nil {
		t.Fatalf("key reads: %v", err)
	}
	ts := tableCounters(t, pool, "events", func(ts collector.TableStats) bool {
		return ts.NTupIns >= 50000 && ts.IdxScan >= 2000
	})
	checkReadCounters(t, pool, ts, vacuum)
}

func checkReadCounters(t *testing.T, pool *pgxpool.Pool, ts collector.TableStats, vacuum bool) {
	t.Helper()
	ctx := context.Background()
	idx := collector.IndexStats{SchemaName: ts.SchemaName, RelName: ts.RelName, IsValid: true}
	err := pool.QueryRow(ctx, `SELECT indexrelid, indexrelname, idx_scan,
		idx_tup_read, idx_tup_fetch FROM pg_stat_user_indexes
		WHERE schemaname = $1 AND relname = $2 AND indexrelname = 'events_k'`,
		ts.SchemaName, ts.RelName).Scan(&idx.IndexRelID, &idx.IndexRelName,
		&idx.IdxScan, &idx.IdxTupRead, &idx.IdxTupFetch)
	if err != nil || idx.IdxScan < 2000 || idx.IdxTupRead < 200000 {
		t.Fatalf("index work %+v, want 2000 scans returning 200000 entries: %v", idx, err)
	}
	if vacuum && ts.IdxTupFetch != 0 {
		t.Fatalf("expected index-only reads after vacuum, fetched %d tuples", ts.IdxTupFetch)
	}
	snap := &collector.Snapshot{
		Tables: []collector.TableStats{ts}, Indexes: []collector.IndexStats{idx},
	}
	tc, ok, err := New(pool, admissionConfig(), admitNoLog).TableContext(ctx, snap,
		"admit_gate.events")
	if err != nil || !ok {
		t.Fatalf("context: ok %v err %v", ok, err)
	}
	if tc.Workload != "oltp_read" || tc.WriteRate > 30 || !tc.ColumnsKnown || !tc.WriteRateKnown {
		t.Fatalf("counters %+v: write rate %.1f%% workload %q columns known %t, want "+
			"read-mostly with columns", ts, tc.WriteRate, tc.Workload, tc.ColumnsKnown)
	}
}

func emptyItems(t *testing.T, pool *pgxpool.Pool) *collector.Snapshot {
	t.Helper()
	// In admit_gate, so the schema's cleanup drops it: later tests expect
	// the database without HypoPG unless they install it themselves.
	if _, err := pool.Exec(t.Context(), `CREATE EXTENSION IF NOT EXISTS hypopg WITH SCHEMA admit_gate;
		CREATE TABLE admit_gate.items (id int PRIMARY KEY, category int, v int)
			WITH (fillfactor = 100);
		CREATE INDEX items_v ON admit_gate.items (v)`); err != nil {
		t.Fatalf("create write fixture: %v", err)
	}
	before := fixtureCounters(t, pool, "admit_gate", "items")
	if before.Tables[0].NTupIns != 0 || len(before.Indexes) != 2 {
		t.Fatalf("expected empty items and two indexes: %+v", before.Tables[0])
	}
	return before
}

// A table whose writes are inserts and non-HOT updates (the updated column
// is indexed) is write-heavy, and its candidate is measured by HypoPG and
// verified instead of refused as "write-heavy with low estimated
// improvement" (which master did before any measurement).
func TestAdmit_NonHOTUpdateHeavyTableIsVerified(t *testing.T) {
	pool := admitDBPool(t)
	ctx := context.Background()
	if !hypopgInstallable(t, pool) {
		t.Skip("HypoPG server extension unavailable; write-heavy what-if not verified")
	}
	before := emptyItems(t, pool)
	if _, err := pool.Exec(ctx, `
		INSERT INTO admit_gate.items SELECT g, g % 10000, 0 FROM generate_series(1, 200000) g;
		ANALYZE admit_gate.items;
		SET enable_seqscan = off;
		UPDATE admit_gate.items SET v = v + 1 WHERE id <= 30000;
		RESET enable_seqscan`); err != nil {
		t.Fatalf("workload: %v", err)
	}
	ts := tableCounters(t, pool, "items", func(ts collector.TableStats) bool {
		return ts.NTupIns >= 200000 && ts.NTupUpd >= 30000
	})
	snap := fixtureCounters(t, pool, "admit_gate", "items")
	snap.Queries = []collector.QueryStats{{QueryID: 7, Calls: 1000, MeanExecTime: 20,
		TotalExecTime: 20000,
		Query:         "SELECT id FROM admit_gate.items WHERE category = $1"}}
	dayOfQueries(t, pool, snap, 7)
	delta := pricedFixtureDay(t, pool, before, snap)
	if delta.NTupIns != ts.NTupIns || delta.NTupUpd != ts.NTupUpd {
		t.Fatalf("delta %+v lost writes from %+v", delta, ts)
	}
	o := New(pool, admissionConfig(), admitNoLog)
	tc, ok, err := o.TableContext(ctx, snap, "admit_gate.items")
	if err != nil || !ok {
		t.Fatalf("context: ok %v err %v", ok, err)
	}
	if tc.WriteRate <= 70 || tc.Workload != "oltp_write" {
		t.Fatalf("counters %+v: write rate %.1f%% (%s), want write-heavy", ts, tc.WriteRate,
			tc.Workload)
	}
	a := o.Admit(ctx, Recommendation{IndexType: "btree", DDL: "CREATE INDEX CONCURRENTLY " +
		"items_category ON admit_gate.items (category)"}, tc)
	if a.Outcome != AdmitAccepted || a.Rec.WhatIf != WhatIfVerified ||
		a.Rec.EstimatedImprovementPct < 15 {
		t.Fatalf("admission = %s (%s): verdict %q improvement %.1f%%, want verified", a.Outcome,
			a.Reason, a.Rec.WhatIf, a.Rec.EstimatedImprovementPct)
	}
}

func hypopgInstallable(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(), `SELECT EXISTS
		(SELECT 1 FROM pg_available_extensions WHERE name = 'hypopg')`).Scan(&ok); err != nil {
		t.Fatal(fmt.Errorf("read pg_available_extensions: %w", err))
	}
	return ok
}

// A canceled catalog read is an error the caller sees, not an empty list.
func TestFetchColumns_CanceledReadIsAnError(t *testing.T) {
	pool := admitDBPool(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cols, err := fetchColumns(ctx, pool, "admit_gate", "anything")
	if err == nil || cols != nil {
		t.Fatalf("canceled read: columns %v err %v, want an error", cols, err)
	}
}
