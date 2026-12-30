package firstlook

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// Both possible suppliers of the smallint column are near its limit.
// Without the binding, either looks almost empty as a bigint sequence.
const movingDefaultFixture = `
DROP EXTENSION IF EXISTS pg_hint_plan;
CREATE SCHEMA a_move;
CREATE SCHEMA b_move;
DO $body$
BEGIN
  FOR i IN 1..1001 LOOP
    EXECUTE format('CREATE SEQUENCE a_move.q%s AS bigint', lpad(i::text, 4, '0'));
  END LOOP;
END $body$;
CREATE TABLE a_move.child (id smallint DEFAULT nextval('a_move.q1001'));
SELECT setval('a_move.q0001', 32000), setval('a_move.q1001', 32000);
SET lock_timeout = '250ms';
SET statement_timeout = '2s'`

// The observer commits the DDL synchronously after page one releases its locks.
// The reader cannot start page two until this callback returns.
type sequenceChangeTrace struct {
	sequenceLockTrace
	ddl     string
	changed bool
}

func (tr *sequenceChangeTrace) TraceQueryEnd(ctx context.Context, c *pgx.Conn,
	data pgx.TraceQueryEndData) {
	tr.sequenceLockTrace.TraceQueryEnd(ctx, c, data)
	if tr.err != nil || tr.changed || len(tr.held) != 1 || data.CommandTag.String() != "ROLLBACK" {
		return
	}
	tr.changed = true
	ddlCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, tr.err = tr.observer.Exec(ddlCtx, tr.ddl)
}

func TestFirstLookSequenceSnapshot(t *testing.T) {
	for _, tc := range []struct{ name, ddl, after string }{
		{"default", `ALTER TABLE a_move.child ALTER COLUMN id
			SET DEFAULT nextval('a_move.q0001')`, "a_move.q0001"},
		{"rename", `ALTER SEQUENCE a_move.q1001 RENAME TO moved;
			ALTER SEQUENCE a_move.q0001 RENAME TO q1001`, "a_move.moved"},
		{"schema", `ALTER SEQUENCE a_move.q1001 SET SCHEMA b_move;
			CREATE SEQUENCE a_move.q1001`, "b_move.q1001"},
		{"replacement", `ALTER TABLE a_move.child ALTER COLUMN id DROP DEFAULT;
			DROP SEQUENCE a_move.q1001;
			CREATE SEQUENCE a_move.q1001;
			SELECT setval('a_move.q1001', 32000);
			ALTER TABLE a_move.child ALTER COLUMN id SET DEFAULT nextval('a_move.q1001')`,
			"a_move.q1001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runSequenceChange(t, tc.ddl, tc.after)
		})
	}
}

func runSequenceChange(t *testing.T, ddl, after string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	dsn := testdb.CreateDatabase(t, "firstlook_move")
	observer, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	if _, err := observer.Exec(ctx, movingDefaultFixture); err != nil {
		t.Fatal(err)
	}
	requireSequenceDefault(t, ctx, observer, "a_move.q1001")
	tr := &sequenceChangeTrace{sequenceLockTrace: sequenceLockTrace{observer: observer}, ddl: ddl}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = tr
	pool := warmSingleConnConfig(t, ctx, cfg)
	p := &pass{pool: pool, opts: testOptions("app").withDefaults(), report: &Report{}}
	defer p.close()
	if err := p.run(ctx, step{rules: []string{RuleSequenceRunway}, fn: p.sequences}); err != nil {
		t.Fatal(err)
	}
	if tr.err != nil || !tr.changed || len(tr.held) == 0 || slices.Max(tr.held) > 1000 {
		t.Fatalf("change ran = %t, locks = %v, error = %v", tr.changed, tr.held, tr.err)
	}
	requireSequenceDefault(t, ctx, observer, after)
	checkSequenceChange(t, *p.report, after, tr.rows)
}

func requireSequenceDefault(t *testing.T, ctx context.Context, conn *pgx.Conn, want string) {
	t.Helper()
	const binding = `SELECT n.nspname || '.' || c.relname,
		pg_catalog.pg_sequence_last_value(c.oid::regclass)
		FROM pg_catalog.pg_attrdef a
		JOIN pg_catalog.pg_depend d ON d.classid = a.tableoid AND d.objid = a.oid
		JOIN pg_catalog.pg_class c ON d.refclassid = c.tableoid AND d.refobjid = c.oid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE a.adrelid = 'a_move.child'::regclass AND a.adnum = 1 AND c.relkind = 'S'`
	var name string
	var value int64
	err := conn.QueryRow(ctx, binding).Scan(&name, &value)
	if err != nil || name != want || value != 32000 {
		t.Fatalf("default = %s at %d, want %s at 32000, error %v", name, value, want, err)
	}
}

func checkSequenceChange(t *testing.T, r Report, after string, rows int64) {
	t.Helper()
	check := checkStatus(r, RuleSequenceRunway)
	if check.Status == CheckDegraded {
		if len(r.Items) != 0 || strings.TrimSpace(check.Note) == "" ||
			strings.Contains(check.Note, "timeout") {
			t.Fatalf("incomplete read must explain the change without findings: %+v", r)
		}
		return
	}
	if after != "a_move.q0001" {
		t.Fatalf("sequence identity changed to %s without degradation: %+v", after, r)
	}
	if check.Status != CheckFinding || len(r.Items) != 1 || rows != 1001 {
		t.Fatalf("both committed defaults are critical, got %+v after %d rows", r, rows)
	}
	item := r.Items[0]
	if item.Rule != RuleSequenceRunway || item.Severity != SeverityCritical ||
		item.Object != "a_move.q1001" || !strings.Contains(item.Detail, "a_move.child.id") ||
		!strings.Contains(item.Detail, "32767") {
		t.Fatalf("lost the original smallint binding: %+v", item)
	}
}
