// Package seed prepares the pilot target and findings for isolated PostgreSQL tests.
// It has no coordinator dependency, so internal stage tests can use it directly.
package seed

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/optimizer"
)

const DDL = "CREATE INDEX CONCURRENTLY pilot_ops_region ON public.pilot_ops (region)"
const DropDDL = `DROP INDEX CONCURRENTLY IF EXISTS "public"."pilot_ops_region"`

// Operator creates the account used by direct plan-store approvals in
// disposable tests. Call before review and never at dispatch or resumption.
func Operator(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `INSERT INTO sage.users(id,email,password,role)
  VALUES(7,'pilot-operator@example.test','unusable-test-hash','operator')`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed pilot operator: %v %v", tag, err)
	}
}

// Findings creates a table, regression finding and matching optimizer recommendation.
func Findings(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `CREATE TABLE public.pilot_ops(region text);
  INSERT INTO sage.findings(category,severity,object_type,object_identifier,title,detail)
  VALUES ('query_regression','warning','query','queryid:-9223372036854775807','test',
   '{"queryid":-9223372036854775807,"query":"private literal"}')`)
	if err != nil {
		t.Fatal(err)
	}
	f := analyzer.OptimizerRecommendationFinding(optimizer.Recommendation{
		Table: "public.pilot_ops", DDL: DDL, DropDDL: DropDDL, Severity: "warning",
		AffectedQueryIDs: []int64{-9223372036854775807}})
	detail, err := json.Marshal(f.Detail)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO sage.findings(category,severity,object_type,
  object_identifier,title,detail,recommended_sql,rollback_sql)
  VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, f.Category, f.Severity, f.ObjectType,
		f.ObjectIdentifier, f.Title, string(detail), f.RecommendedSQL, f.RollbackSQL)
	if err != nil {
		t.Fatal(err)
	}
}

// Regression prepares a matching candidate and two complete hourly rollups.
// It deliberately leaves the review, plan and approval tables untouched.
func Regression(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	Findings(t, pool)
	_, err := pool.Exec(context.Background(), `
  INSERT INTO sage.query_rollup_hourly(queryid,hour,calls,exec_ms,
  rows,shared_blks_hit,shared_blks_read,temp_blks_read,temp_blks_written,epoch_break,pairs)
  SELECT -9223372036854775807,date_trunc('hour',now())-i*interval '1 hour',
    100,CASE WHEN i=1 THEN 250 ELSE 100 END,100,100,0,0,0,false,5
  FROM generate_series(1,2) i`)
	if err != nil {
		t.Fatal(err)
	}
}
