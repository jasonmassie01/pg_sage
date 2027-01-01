package migration

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Catalog fixtures and a DDL role are shared within this test, not with other tests.
// A real transactional rewrite is the control, independent of the score.
func TestReaderBindingColumnEvidence(t *testing.T) {
	pool, ctx := requireDB(t)
	mustExecAll(t, ctx, pool, "CREATE SCHEMA rb_own")
	t.Cleanup(func() {
		mustExecAll(t, context.Background(), pool,
			"DROP SCHEMA rb_own CASCADE", "DROP TABLE IF EXISTS public.rb_same",
			"DROP ROLE IF EXISTS rb_owner")
	})
	mustExecAll(t, ctx, pool,
		"CREATE TABLE rb_own.rb_same(code text)",
		"CREATE TABLE public.rb_same(code varchar(8))",
		"INSERT INTO rb_own.rb_same SELECT i::text FROM generate_series(1,20000) i",
		"ANALYZE rb_own.rb_same", "ANALYZE public.rb_same",
		"CREATE ROLE rb_owner", "ALTER ROLE rb_owner SET search_path = rb_own, public")
	const change = "ALTER TABLE rb_same ALTER COLUMN code TYPE varchar(16)"
	requirePhysicalRewrite(t, ctx, pool, change)
	ra := NewRiskAssessor(pool, func(string, string, ...any) {})
	found := classifyText("SET lock_timeout=500;"+change, 190000, defaultStatementClassifier())
	st := found.Statements[1]
	for i := range st.Classifications {
		st.Classifications[i].SessionRole = "rb_owner"
	}
	report, err := reviewStatement(ctx, ra, st, false)
	if err != nil || len(report.Hazards) != 1 {
		t.Fatalf("review=%+v error=%v", report, err)
	}
	h := report.Hazards[0]
	if !h.RequiresRewrite || h.LiveRows != 20000 || h.Table != "rb_own.rb_same" ||
		report.Verdict != VerdictRisky {
		t.Errorf("wrong type, size or target: %+v", report)
	}
	checkRefinementScope(t, ctx, ra, change)
}

func checkRefinementScope(t *testing.T, ctx context.Context, ra *RiskAssessor, change string) {
	t.Helper()
	for _, schema := range []string{"", "public.", "rb_own."} {
		query := strings.Replace(change, "rb_same", schema+"rb_same", 1)
		cs, err := ClassifyStatements(ctx, ra.catalog(), query, 190000)
		if err != nil || len(cs.Statements) != 1 || len(cs.Statements[0].Classifications) < 1 {
			t.Fatalf("no change classification for %q: %+v %v", schema, cs, err)
		}
		c := cs.Statements[0].Classifications[0]
		if c.RequiresRewrite != (schema != "public.") || c.RuleID != "ddl_alter_type_rewrite" {
			t.Errorf("wrong assumption for schema %q: %+v", schema, c)
		}
	}
}

func requirePhysicalRewrite(t *testing.T, ctx context.Context, pool *pgxpool.Pool, change string) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}()
	if _, err := tx.Exec(ctx, "SET LOCAL search_path=rb_own,public"); err != nil {
		t.Fatal(err)
	}
	const inspect = "SELECT pg_catalog.pg_relation_filenode('rb_same'::regclass)"
	var before, after uint32
	if err := tx.QueryRow(ctx, inspect).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, change); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, inspect).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before == 0 || before == after {
		t.Fatalf("expected a rewrite: %d -> %d", before, after)
	}
}

func TestReaderBindingImplicitIndexes(t *testing.T) {
	t.Parallel()
	const relocate = "ALTER TABLE app.t SET SCHEMA archive;ALTER TABLE stage.t SET SCHEMA app;"
	const rename = "ALTER TABLE app.t RENAME CONSTRAINT uq_a TO retired;" +
		"ALTER TABLE app.t RENAME CONSTRAINT uq_b TO uq_a;"
	for _, sql := range []string{
		relocate + "DROP INDEX app.ix", relocate + "REINDEX INDEX app.ix",
		rename + "REINDEX INDEX app.uq_a",
		relocate + "ALTER TABLE app.other ADD CONSTRAINT uq UNIQUE USING INDEX ix",
	} {
		st := readerSafetyLast(t, sql, 19)
		if st.GuardedRewrite != "" || st.Verdict == VerdictSafe {
			t.Errorf("standalone advice could change another index: %+v", st)
		}
	}
	for _, prefix := range []string{"", "BEGIN;" + relocate + "ROLLBACK;"} {
		st := readerSafetyLast(t, prefix+"DROP INDEX app.ix", 19)
		if !parserAvailable {
			if st.Status != StatementUnrecognized || st.GuardedRewrite != "" ||
				st.Verdict == VerdictSafe {
				t.Errorf("portable reader cannot prove a DROP INDEX rewrite: %+v", st)
			}
		} else if !strings.Contains(st.GuardedRewrite, "DROP INDEX CONCURRENTLY app.ix") {
			t.Errorf("missing stable control: %+v", st)
		}
	}
}

func TestReaderBindingVersionedIndex(t *testing.T) {
	t.Parallel()
	const sql = "CREATE UNIQUE INDEX CONCURRENTLY uq ON app.t(id) NULLS NOT DISTINCT"
	st := readerSafetyLast(t, sql, 14)
	if st.Status != StatementUnrecognized || st.Verdict == VerdictSafe || st.GuardedRewrite != "" {
		t.Errorf("PG14 accepted a PG15+ index: %+v", st)
	}
	if parserAvailable && readerSafetyLast(t, sql, 15).Verdict != VerdictSafe {
		t.Error("PG15 lost support for a concurrent unique index")
	}
}

func TestReaderBindingExpression(t *testing.T) {
	t.Parallel()
	const rename = "ALTER TABLE app.t RENAME COLUMN x TO old_x;" +
		"ALTER TABLE app.t RENAME COLUMN y TO x;"
	const change = "ALTER TABLE app.t ALTER COLUMN z TYPE bigint USING x"
	st := readerSafetyLast(t, rename+change, 19)
	if st.GuardedRewrite != "" || st.Note == "" || st.Verdict == VerdictSafe {
		t.Errorf("referenced column changed identity before USING: %+v", st)
	}
}

func TestReaderBindingNonASCIIName(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{"ALTER TABLE app.t DROP COLUMN obsolete\u00a0",
		"ALTER TABLE app.t DROP CONSTRAINT old\u00a0", "DROP TABLE app.old\u00a0",
		"DROP INDEX app.ix\u2007"} {
		st := readerSafetyLast(t, sql+" ;", 19)
		if st.Statement != sql || (st.GuardedRewrite != "" &&
			!strings.Contains(st.GuardedRewrite, strings.TrimPrefix(sql, "DROP INDEX "))) {
			t.Errorf("identifier changed from %q to %q, proposed %q", sql, st.Statement,
				st.GuardedRewrite)
		}
	}
}

func TestReaderBindingDomain(t *testing.T) {
	t.Parallel()
	st := scopeReview(t, &statsQuerier{rows: 20000}, "ALTER TABLE app.t ADD qty app.qty")
	if st.Status != StatementUnrecognized || st.Verdict != VerdictRisky ||
		!st.LockTimeoutMissing || len(st.Hazards) != 1 || st.GuardedRewrite != "" ||
		st.Hazards[0].LockLevel != lockAccessExclusive {
		t.Errorf("lock evidence lost on unknown domain: %+v", st)
	}
}

func TestReaderBindingPreparedBounds(t *testing.T) {
	t.Parallel()
	const head = "BEGIN; SET LOCAL lock_timeout=500; "
	const ddl = "; ALTER TABLE app.t ADD c int"
	for _, end := range []string{"PREPARE TRANSACTION'gid'", "PREPARE TRANSACTION 'gid'"} {
		st := readerSafetyLast(t, head+end+ddl, 19)
		if !st.LockTimeoutMissing || st.Verdict == VerdictSafe {
			t.Errorf("expired bound after %q: %+v", end, st)
		}
	}
	st := readerSafetyLast(t, head+"PREPARE p AS SELECT 1"+ddl, 19)
	if st.LockTimeoutMissing {
		t.Error("preparing a statement ended the transaction")
	}
}
