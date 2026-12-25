package seed

import (
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestMain(m *testing.M) {
	os.Exit(testdb.Run(m.Run, "internal/testsupport/pilotfixture/seed"))
}

// A single test owns this empty schema. Seed creates the named table once,
// so callers must never share a target database between concurrent seeders.
func TestRegressionContainsOnlyMatchingEvidence(t *testing.T) {
	ctx := t.Context()
	p := testdb.Pool(t)
	if err := schema.Bootstrap(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := schema.MigrateConfigSchema(ctx, p); err != nil {
		t.Fatal(err)
	}
	before := dbHour(t, p)
	Regression(t, p)
	after := dbHour(t, p)
	checkHours(t, p, before, after)
	checkRecommendation(t, p)
	var user bool
	const exists = "SELECT EXISTS(SELECT FROM sage.users WHERE id=7)"
	if err := p.QueryRow(ctx, exists).Scan(&user); err != nil || user {
		t.Fatalf("evidence seed created an approver: %t %v", user, err)
	}
	Operator(t, p)
	var scoped bool
	err := p.QueryRow(ctx, `SELECT EXISTS(SELECT FROM sage.users WHERE id=7
 AND role='operator' AND email='pilot-operator@example.test')
 AND NOT EXISTS(SELECT FROM sage.review_run)
 AND NOT EXISTS(SELECT FROM sage.review_trigger)
 AND NOT EXISTS(SELECT FROM sage.plan)
 AND NOT EXISTS(SELECT FROM sage.plan_approval)
 AND NOT EXISTS(SELECT FROM sage.action_queue)
 AND NOT EXISTS(SELECT FROM sage.action_log)
 AND to_regclass('public.pilot_ops_region') IS NULL`).Scan(&scoped)
	if err != nil || !scoped {
		t.Fatalf("unexpected privilege, queued work, review or DDL: %t %v", scoped, err)
	}
}

func dbHour(t *testing.T, p *pgxpool.Pool) time.Time {
	t.Helper()
	var hour time.Time
	err := p.QueryRow(t.Context(), "SELECT date_trunc('hour',now())").Scan(&hour)
	if err != nil {
		t.Fatal(err)
	}
	return hour
}

func checkHours(t *testing.T, p *pgxpool.Pool, before, after time.Time) {
	t.Helper()
	var first, last time.Time
	var valid bool
	err := p.QueryRow(t.Context(), `SELECT min(hour),max(hour),
 count(*)=2 AND bool_and(queryid = -9223372036854775807 AND calls=100 AND pairs=5
  AND rows=100 AND shared_blks_hit=100 AND shared_blks_read=0 AND NOT epoch_break)
 AND array_agg(exec_ms::float8/calls ORDER BY hour)=ARRAY[1,2.5]::float8[]
 FROM sage.query_rollup_hourly`).Scan(&first, &last, &valid)
	hour := last.Add(time.Hour)
	if err != nil || !valid || last.Sub(first) != time.Hour ||
		hour.Before(before) || hour.After(after) {
		t.Fatalf("unexpected completed bucket pair: %v %v %t %v", first, last, valid, err)
	}
}

func checkRecommendation(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	var matched bool
	err := p.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM sage.findings)=2
 AND EXISTS(SELECT FROM sage.findings r JOIN sage.findings i
 ON i.detail->'queryids'=jsonb_build_array(r.detail->'queryid')
 WHERE r.category='query_regression' AND r.detail->>'queryid'='-9223372036854775807'
 AND r.object_identifier='queryid:-9223372036854775807'
 AND i.category='missing_index' AND i.object_type='index'
 AND i.detail->>'table'='public.pilot_ops'
 AND i.recommended_sql=$1 AND i.detail->>'ddl'=$1
 AND i.rollback_sql=$2 AND i.detail->>'drop_ddl'=$2
 AND i.detail->'hypopg_validated'='false'::jsonb)
 AND EXISTS(SELECT FROM pg_attribute WHERE attrelid='public.pilot_ops'::regclass
 AND attname='region' AND atttypid='text'::regtype AND NOT attisdropped)`, DDL, DropDDL).
		Scan(&matched)
	if err != nil || !matched {
		t.Fatalf("optimizer and regression must share a single exact target: %t %v", matched, err)
	}
}
