//go:build integration

package producercontract

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
)

// The same dead tuples should produce advice only under high I/O and a
// runnable statement on the boundary. Isolated database, no concurrent writers.
func TestProducerVacuum(t *testing.T) {
	db, e := plant(t)
	ctx := t.Context()
	dead := plantDeadRows(t, db)
	snap := &collector.Snapshot{Tables: []collector.TableStats{dead},
		Queries: []collector.QueryStats{{TotalExecTime: 100, BlkReadTime: 51}}}
	for _, rule := range analyzer.AllRules {
		if rule.Name != "table_bloat" {
			continue
		}
		blocked := rule.Fn(snap, nil, config.DefaultConfig(), nil)
		if len(blocked) != 1 || blocked[0].RecommendedSQL != "" ||
			blocked[0].Detail["deferred_reason"] != "io_saturated" {
			t.Fatalf("expected deferral under load, got %+v", blocked)
		}
	}
	snap.Queries[0].BlkReadTime = 50
	f := emitted(t, "table_bloat", "vacuum_table", snap)
	if f.RollbackSQL != "" || f.ObjectIdentifier != "public.line_items" {
		t.Fatalf("wrong target or inverse: %s %s", f.ObjectIdentifier, f.RollbackSQL)
	}
	id := save(t, db, f, f.RecommendedSQL, "")
	action, err := e.ExecuteFinding(ctx, id, f.RecommendedSQL, "", nil)
	if err != nil || action <= 0 {
		t.Fatalf("vacuum %d: %v", action, err)
	}
	var ok bool
	for until := time.Now().Add(8 * time.Second); ; {
		err = db.QueryRow(ctx, `SELECT l.finding_id=$1 AND l.sql_executed=$2
            AND t.vacuum_count=1 AND t.last_vacuum IS NOT NULL
            AND (SELECT count(*) FROM public.line_items)=6000
            FROM sage.action_log l, pg_stat_user_tables t
            WHERE t.relid=$3 AND l.id=$4`, id, f.RecommendedSQL, dead.RelID, action).Scan(&ok)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			return
		}
		if time.Now().After(until) {
			t.Fatal("missing vacuum, incorrect receipt or changed rows")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func plantDeadRows(t *testing.T, db *pgxpool.Pool) collector.TableStats {
	t.Helper()
	ctx := t.Context()
	p, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn := p.Hijack()
	_, err = conn.Exec(ctx, `CREATE TABLE public.line_items(id int) WITH (autovacuum_enabled=false);
        INSERT INTO public.line_items SELECT generate_series(1,12000);
        DELETE FROM public.line_items WHERE id>6000`)
	closeErr := conn.Close(ctx)
	if err != nil || closeErr != nil {
		t.Fatalf("prepare rows: %v, close writer: %v", err, closeErr)
	}
	var row collector.TableStats
	for until := time.Now().Add(5 * time.Second); ; {
		err = db.QueryRow(ctx, `SELECT relid,schemaname,relname,n_live_tup,n_dead_tup
            FROM pg_stat_user_tables WHERE relid='public.line_items'::regclass AND vacuum_count=0`).
			Scan(&row.RelID, &row.SchemaName, &row.RelName, &row.NLiveTup, &row.NDeadTup)
		if err != nil {
			t.Fatal(err)
		}
		if row.NLiveTup == 6000 && row.NDeadTup == 6000 {
			return row
		}
		if time.Now().After(until) {
			t.Fatalf("live=%d dead=%d", row.NLiveTup, row.NDeadTup)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
