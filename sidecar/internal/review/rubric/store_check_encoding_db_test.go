package rubric

import (
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Poolers can disable statement preparation. Without parameter descriptions,
// pgx encodes []byte as bytea instead of JSON. Exercise the real wire protocol.
// Concurrent writers are covered by TestStoreDB_TwoRunsForOneDatabaseGiveOneRunningRow.
func TestStoreDB_CheckEncoding(t *testing.T) {
	for _, mode := range []pgx.QueryExecMode{
		pgx.QueryExecModeCacheStatement, pgx.QueryExecModeExec, pgx.QueryExecModeSimpleProtocol,
	} {
		t.Run(mode.String(), func(t *testing.T) {
			base, ctx := livePool(t)
			cfg := base.Config()
			cfg.ConnConfig.DefaultQueryExecMode = mode
			pool, err := pgxpool.NewWithConfig(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			s := NewStore(pool)
			id, err := s.Start(ctx, spec1("orders"))
			if err != nil || id <= 0 {
				t.Fatalf("start run: id=%d, err=%v", id, err)
			}
			g := Grade{Dimensions: []DimensionGrade{
				{Dimension: "safety", Checks: []CheckResult{{Check: "owner", Status: StatusWarn,
					Weight: 2, Evidence: []string{"schema/'quoted'", "path\\\"line\n2"}}}},
				{Dimension: "empty", Checks: []CheckResult{}},
				{Dimension: "unknown"},
			}}
			checkEncodingRollback(t, s, id, g)
			if err := s.Finish(ctx, id, RunDone, &g, ""); err != nil {
				t.Fatalf("finish grade: %v", err)
			}
			got, err := s.Latest(ctx, "orders", 1)
			if err != nil || len(got) != 1 || got[0].ID != id || got[0].Status != RunDone ||
				!reflect.DeepEqual(got[0].Grade.Dimensions, g.Dimensions) {
				t.Fatalf("grade readback: %+v err=%v", got, err)
			}
		})
	}
}

func checkEncodingRollback(t *testing.T, s *Store, id int64, g Grade) {
	t.Helper()
	// A late constraint failure must leave the run retryable with no partial checks.
	g.Dimensions = append(g.Dimensions, DimensionGrade{Dimension: "bad", Coverage: 101})
	err := s.Finish(t.Context(), id, RunDone, &g, "")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("want coverage constraint error on the final dimension, got %v", err)
	}
	var clean bool
	err = s.pool.QueryRow(t.Context(), `SELECT status='running' AND finished_at IS NULL
        AND NOT EXISTS (SELECT 1 FROM sage.review_grade WHERE run_id=$1)
        FROM sage.review_run WHERE id=$1`, id).Scan(&clean)
	if err != nil || !clean {
		t.Fatalf("partial grade after failure: clean=%v err=%v", clean, err)
	}
}
