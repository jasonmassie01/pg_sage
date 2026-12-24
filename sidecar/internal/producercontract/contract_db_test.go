//go:build integration

package producercontract

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// No concurrent actors. Each producer gets a separate database so another test
// cannot supply the condition, consume the policy budget or change the read-back.
func plant(t *testing.T) (*pgxpool.Pool, *executor.Executor) {
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "producer"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := schema.MigrateConfigSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `CREATE TABLE public.parent(id bigint PRIMARY KEY);
    CREATE TABLE public.order_items(parent_id bigint REFERENCES public.parent(id));
    CREATE TABLE public.other(id int) WITH (autovacuum_enabled=false);
    INSERT INTO public.other SELECT generate_series(1,12000);
    INSERT INTO public.parent VALUES (1);
    INSERT INTO public.order_items VALUES (1)`)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Trust.Level = "advisory"
	e := executor.New(pool, cfg, time.Time{}, func(string, string, ...any) {})
	doc := policy.UnattendedProfile()
	doc.MaintenanceWindows = []string{"always"}
	e.EnableStandingPolicyDocument(doc, nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := e.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	return pool, e
}

func emitted(t *testing.T, rule, action string, snap *collector.Snapshot) analyzer.Finding {
	t.Helper()
	for _, r := range analyzer.AllRules {
		if r.Name != rule {
			continue
		}
		list := r.Fn(snap, nil, config.DefaultConfig(), nil)
		if len(list) != 1 {
			t.Fatalf("%s produced %d findings", rule, len(list))
		}
		sql := list[0].RecommendedSQL
		if err := executor.ValidateExecutorSQL(sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		if kind := executor.ActionTypeForSQL(sql); kind != action {
			t.Fatalf("%s classified as %q, expected %s", sql, kind, action)
		}
		return list[0]
	}
	t.Fatalf("unregistered producer %s", rule)
	return analyzer.Finding{}
}

func save(t *testing.T, db *pgxpool.Pool, f analyzer.Finding, sql, undo string) int {
	t.Helper()
	var id int
	err := db.QueryRow(t.Context(), `INSERT INTO sage.findings(category,severity,object_type,
    object_identifier,title,detail,recommendation,recommended_sql,rollback_sql)
    VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`,
		f.Category, f.Severity, f.ObjectType, f.ObjectIdentifier, f.Title, f.Detail,
		f.Recommendation, sql, undo).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestProducerForeignKey(t *testing.T) {
	db, e := plant(t)
	ctx := t.Context()
	var fk collector.ForeignKey
	err := db.QueryRow(ctx, `SELECT c.oid,c.conname,n.nspname,t.relname,n.nspname,p.relname,
        ARRAY[a.attname]::text[] FROM pg_constraint c JOIN pg_class t ON c.conrelid=t.oid
        JOIN pg_namespace n ON n.oid=t.relnamespace JOIN pg_class p ON p.oid=c.confrelid
        JOIN pg_attribute a ON a.attrelid=t.oid AND a.attnum=c.conkey[1]
        WHERE c.conrelid='public.order_items'::regclass AND c.contype='f'`).
		Scan(&fk.OID, &fk.ConstraintName, &fk.Schema, &fk.TableName, &fk.RefSchema,
			&fk.ReferencedTable, &fk.Columns)
	if err != nil {
		t.Fatal(err)
	}
	f := emitted(t, "missing_fk_indexes", "create_index_concurrently", &collector.Snapshot{
		ForeignKeys: []collector.ForeignKey{fk},
		Tables:      []collector.TableStats{{SchemaName: fk.Schema, RelName: fk.TableName}},
	})
	if !recommendation.InverseDropsCreatedIndex(f.RecommendedSQL, f.RollbackSQL) {
		t.Fatalf("wrong undo %q for %q", f.RollbackSQL, f.RecommendedSQL)
	}
	id := save(t, db, f, f.RecommendedSQL, "")
	action, err := e.ExecuteFinding(ctx, id, f.RecommendedSQL, "", nil)
	if !errors.Is(err, executor.ErrFindingUndo) || action != 0 {
		t.Fatalf("missing undo: action=%d err=%v", action, err)
	}
	checkNoIndex(t, db)
	_, err = db.Exec(ctx, "UPDATE sage.findings SET rollback_sql=$1 WHERE id=$2", f.RollbackSQL, id)
	if err != nil {
		t.Fatal(err)
	}
	action, err = e.ExecuteFinding(ctx, id, f.RecommendedSQL, "", nil)
	if err != nil || action < 1 {
		t.Fatalf("create: action=%d err=%v", action, err)
	}
	var count int
	err = db.QueryRow(ctx, `SELECT count(*) FROM pg_index i JOIN pg_class c ON i.indexrelid=c.oid
    WHERE i.indrelid='public.order_items'::regclass AND i.indisvalid AND i.indisready
    AND i.indkey[0]=1 AND c.relname=$1`, f.Detail["index_name"]).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("usable index count=%d err=%v", count, err)
	}
}

func checkNoIndex(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	var n int
	err := db.QueryRow(t.Context(), `SELECT count(*) FROM pg_index
    WHERE indrelid='public.order_items'::regclass`).Scan(&n)
	if err != nil || n != 0 {
		t.Fatalf("missing undo left %d indexes err=%v", n, err)
	}
}

func TestProducerStaleStatistics(t *testing.T) {
	db, e := plant(t)
	ctx := t.Context()
	row := collector.TableStats{SchemaName: "public", RelName: "other"}
	err := db.QueryRow(ctx, `SELECT 'public.other'::regclass::oid,count(*) FROM public.other`).
		Scan(&row.RelID, &row.NLiveTup)
	if err != nil {
		t.Fatal(err)
	}
	var studied bool
	err = db.QueryRow(ctx, "SELECT EXISTS(SELECT FROM pg_stats WHERE schemaname='public' AND tablename='other')").Scan(&studied)
	if err != nil || studied {
		t.Fatalf("expected an unstudied relation: %t %v", studied, err)
	}
	row.StatsState = "absent"
	row.ModSinceAnalyze = row.NLiveTup
	f := emitted(t, "stale_statistics", "analyze_table", &collector.Snapshot{
		Tables: []collector.TableStats{row},
	})
	multi := strings.TrimSuffix(f.RecommendedSQL, ";") + ", public.order_items;"
	id := save(t, db, f, multi, "")
	action, err := e.ExecuteFinding(ctx, id, multi, "", nil)
	if action != 0 || err == nil || !strings.Contains(err.Error(), "one schema-qualified table") {
		t.Fatalf("multi-relation ANALYZE: action=%d err=%v", action, err)
	}
	checkEstimate(t, db, row.RelID, -1)
	_, err = db.Exec(ctx, "UPDATE sage.findings SET recommended_sql=$1 WHERE id=$2",
		f.RecommendedSQL, id)
	if err != nil {
		t.Fatal(err)
	}
	action, err = e.ExecuteFinding(ctx, id, f.RecommendedSQL, "", nil)
	if err != nil || action < 1 {
		t.Fatalf("ANALYZE: action=%d err=%v", action, err)
	}
	checkEstimate(t, db, row.RelID, row.NLiveTup)
}

func checkEstimate(t *testing.T, db *pgxpool.Pool, oid uint32, want int64) {
	t.Helper()
	var rows int64
	err := db.QueryRow(t.Context(), "SELECT reltuples::bigint FROM pg_class WHERE oid=$1",
		oid).Scan(&rows)
	if err != nil || rows != want {
		t.Fatalf("planner rows=%d want=%d err=%v", rows, want, err)
	}
}
