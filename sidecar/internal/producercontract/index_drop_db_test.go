//go:build integration

package producercontract

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
)

// Every case gets an isolated catalog. Contention across two actors is
// covered by TestIndexDrop_TwoCopiesAtTheSameTime in the executor.
func TestProducerDrop(t *testing.T) {
	for _, tc := range []struct {
		name, ddl, risk string
		invalid         bool
	}{
		{"exact", "CREATE INDEX keep_idx ON public.other(id)", "safe", false},
		{"prefix", `ALTER TABLE public.other ADD COLUMN state int;
           CREATE INDEX keep_idx ON public.other(id,state)`, "high_risk", false},
		{"broken", "CREATE INDEX CONCURRENTLY drop_idx ON public.other ((id/0))", "safe", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, e := plant(t)
			_, err := db.Exec(t.Context(), tc.ddl)
			if tc.invalid {
				var server *pgconn.PgError
				if !errors.As(err, &server) || server.Code != "22012" {
					t.Fatalf("expected a failed concurrent build, got %v", err)
				}
			} else if err == nil {
				_, err = db.Exec(t.Context(), "CREATE INDEX drop_idx ON public.other(id)")
				if err != nil {
					t.Fatal(err)
				}
			} else {
				t.Fatal(err)
			}
			snap := dropSnapshot(t, db)
			var f analyzer.Finding
			if tc.invalid {
				f = brokenIndex(t, snap)
			} else {
				f = emitted(t, "duplicate_indexes", "drop_unused_index", snap)
			}
			if f.ActionRisk != tc.risk || f.ObjectIdentifier != "public.drop_idx" {
				t.Fatalf("wrong decision %s for %s", f.ActionRisk, f.ObjectIdentifier)
			}
			exerciseDrop(t, db, e, f, !tc.invalid)
		})
	}
}

func dropSnapshot(t *testing.T, db *pgxpool.Pool) *collector.Snapshot {
	t.Helper()
	rows, err := db.Query(t.Context(), `SELECT s.schemaname,s.relname,s.indexrelname,
        s.idx_scan,pg_relation_size(i.indexrelid),i.indisvalid,pg_get_indexdef(i.indexrelid),
        i.indexrelid FROM pg_stat_user_indexes s JOIN pg_index i USING(indexrelid)
        WHERE s.relid='public.other'::regclass ORDER BY i.indexrelid DESC`)
	if err != nil {
		t.Fatal(err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (collector.IndexStats, error) {
		var x collector.IndexStats
		err := r.Scan(&x.SchemaName, &x.RelName, &x.IndexRelName, &x.IdxScan, &x.IndexBytes,
			&x.IsValid, &x.IndexDef, &x.IndexRelID)
		return x, err
	})
	if err != nil || len(list) == 0 {
		t.Fatalf("collect indexes: %d %v", len(list), err)
	}
	return &collector.Snapshot{Indexes: list}
}

func brokenIndex(t *testing.T, s *collector.Snapshot) analyzer.Finding {
	t.Helper()
	for _, r := range analyzer.AllRules {
		if r.Name != "invalid_indexes" {
			continue
		}
		extra := &analyzer.RuleExtras{}
		cfg := config.DefaultConfig()
		if rows := r.Fn(s, nil, cfg, extra); len(rows) != 0 {
			t.Fatal("first observation offered to remove an unfinished build")
		}
		rows := r.Fn(s, nil, cfg, extra)
		if len(rows) != 1 {
			t.Fatalf("second observation gave %d findings", len(rows))
		}
		sql := rows[0].RecommendedSQL
		err := executor.ValidateExecutorSQL(sql)
		if err != nil || executor.ActionTypeForSQL(sql) != "drop_unused_index" {
			t.Fatalf("invalid index proposal %q: %v", sql, err)
		}
		return rows[0]
	}
	t.Fatal("missing invalid_indexes rule")
	return analyzer.Finding{}
}

func exerciseDrop(t *testing.T, db *pgxpool.Pool, e *executor.Executor,
	f analyzer.Finding, keep bool) {
	t.Helper()
	ctx := t.Context()
	user := 1
	if !strings.Contains(f.RollbackSQL, "drop_idx") {
		t.Fatalf("missing rebuild for dropped index: %s", f.RollbackSQL)
	}
	id := save(t, db, f, f.RecommendedSQL, f.RollbackSQL)
	wrong := "CREATE INDEX unrelated ON public.other(id)"
	action, err := e.ExecuteFinding(ctx, id, f.RecommendedSQL, wrong, &user)
	if action != 0 || !errors.Is(err, executor.ErrFindingUndo) {
		t.Fatalf("substituted undo: %d %v", action, err)
	}
	checkDropState(t, db, true, keep)
	action, err = e.ExecuteFinding(ctx, id, f.RecommendedSQL, f.RollbackSQL, &user)
	if err != nil || action < 1 {
		t.Fatalf("drop: %d %v", action, err)
	}
	checkDropState(t, db, false, keep)
	var receipt bool
	err = db.QueryRow(ctx, `SELECT sql_executed=$1 AND finding_id=$2
        AND rollback_sql LIKE '%drop_idx%' FROM sage.action_log WHERE id=$3`,
		f.RecommendedSQL, id, action).Scan(&receipt)
	if err != nil || !receipt {
		t.Fatalf("missing action receipt: %v %v", receipt, err)
	}
}

func checkDropState(t *testing.T, db *pgxpool.Pool, drop, keep bool) {
	t.Helper()
	var target, keeper bool
	err := db.QueryRow(t.Context(), `SELECT to_regclass('public.drop_idx') IS NOT NULL,
        EXISTS(SELECT 1 FROM pg_index WHERE indexrelid=to_regclass('public.keep_idx')
            AND indrelid='public.other'::regclass AND indisvalid AND indisready)`).Scan(
		&target, &keeper)
	if err != nil || target != drop || keeper != keep {
		t.Fatalf("drop target %t want %t, keeper %t want %t: %v", target, drop, keeper, keep, err)
	}
}
