package firstlook

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The first look reads pg_index at the snapshot its repeatable-read
// transaction took in its first statement (open). The index step comes
// after the header and the index, foreign-key and partition reads: seconds
// on a large catalog. A concurrent build that finishes in between is still
// invalid in that pg_index snapshot. Read in the index step, after it had
// finished, the builds in progress showed none, so the build pg_index
// shows running was reported as a failed one: a warning to rebuild an
// index that is valid, or to drop the _ccnew copy a REINDEX CONCURRENTLY
// had already swapped in.
//
// The pass runs as Run runs it (open, header, then the index step, on one
// transaction) and the build finishes between the header and the index
// step, the stretch where the real pass spends its seconds.
func TestInvalidIndexBuildFinishedDuringTheLookIsNotAFailure(t *testing.T) {
	for _, c := range []struct{ name, ddl, index string }{
		{"create index concurrently", "CREATE INDEX CONCURRENTLY t_b ON %s.t (b)", "t_b"},
		{"reindex concurrently", "REINDEX INDEX CONCURRENTLY %s.t_a", "t_a_ccnew"},
	} {
		t.Run(c.name, func(t *testing.T) { buildFinishedDuringTheLook(t, c.ddl, c.index) })
	}
}

func buildFinishedDuringTheLook(t *testing.T, ddl, index string) {
	pool, ctx := livePool(t)
	s, q := liveBuildSchema(t, ctx, pool)
	release := holdSnapshot(t, ctx, pool, q+".t")
	_, res := startBuild(t, ctx, pool, fmt.Sprintf(ddl, q))
	p := &pass{pool: pool, opts: testOptions("app").withDefaults(), report: &Report{}}
	defer p.close()
	if err := p.openOrDegrade(ctx); err != nil {
		t.Fatalf("open: %v", err)
	}
	p.header(ctx)
	if p.tx == nil {
		t.Fatal("the first look's transaction did not survive open and header")
	}
	release()
	if err := <-res; err != nil {
		t.Fatalf("build after release: %v", err)
	}
	requireBuildFinished(t, ctx, pool, q+".t")
	st := p.catalogSteps()[0]
	if !slices.Contains(st.rules, RuleInvalidIndex) {
		t.Fatalf("first step covers %v, want the index step", st.rules)
	}
	if err := p.run(ctx, st); err != nil {
		t.Fatalf("index step: %v", err)
	}
	it := reportItem(t, p.report, RuleInvalidIndex, s+"."+index)
	if it.Severity != SeverityInfo || it.SuggestedSQL != "" ||
		!strings.Contains(it.Title, "in progress") {
		t.Fatalf("a build that finished during the first look was reported as %s %q "+
			"(SQL %q), want the build in progress its pg_index snapshot shows",
			it.Severity, it.Title, it.SuggestedSQL)
	}
}

// requireBuildFinished fails unless every index of table is valid and no
// build of it is in progress, read in a transaction of its own.
func requireBuildFinished(t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	table string) {
	t.Helper()
	var invalid, builds int
	if err := pool.QueryRow(ctx, `SELECT
  (SELECT count(*) FROM pg_catalog.pg_index i
   WHERE i.indrelid = $1::regclass AND NOT i.indisvalid),
  (SELECT count(*) FROM pg_catalog.pg_stat_progress_create_index p
   WHERE p.relid = $1::regclass)`, table).Scan(&invalid, &builds); err != nil {
		t.Fatalf("read %s after the build: %v", table, err)
	}
	if invalid != 0 || builds != 0 {
		t.Fatalf("%s after the build: %d invalid indexes, %d builds in progress, want "+
			"none", table, invalid, builds)
	}
}

// Error propagation: the transaction's first statement reads the builds in
// a savepoint. A role that may not read pg_stat_progress_create_index
// still gets the transaction: open succeeds, its later statements run, and
// the index step reports an invalid index with the failed read as its
// caveat instead of degrading.
func TestOpenSurvivesABuildsReadTheRoleMayNotRun(t *testing.T) {
	admin, ctx := livePool(t)
	s := uniqueSchema("noprogress_")
	q := pgx.Identifier{s}.Sanitize()
	execAll(t, ctx, admin, "CREATE SCHEMA "+q, "CREATE TABLE "+q+".t (v int)",
		"INSERT INTO "+q+".t VALUES (1), (1)", "CREATE ROLE "+s+" NOLOGIN",
		"REVOKE SELECT ON pg_catalog.pg_stat_progress_create_index FROM PUBLIC")
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = admin.Exec(bg, "GRANT SELECT ON pg_catalog.pg_stat_progress_create_index "+
			"TO PUBLIC")
		_, _ = admin.Exec(bg, "DROP SCHEMA "+q+" CASCADE")
		_, _ = admin.Exec(bg, "DROP ROLE "+s)
	})
	if _, err := admin.Exec(ctx, "CREATE UNIQUE INDEX CONCURRENTLY t_v ON "+q+
		".t (v)"); err == nil {
		t.Fatal("unique build over duplicate values unexpectedly succeeded")
	}
	p := &pass{pool: setRolePool(t, ctx, admin, s), opts: testOptions("app").withDefaults(),
		report: &Report{}}
	defer p.close()
	if err := p.open(ctx); err != nil {
		t.Fatalf("open as %s: %v, want the transaction despite the denied read", s, err)
	}
	var jit string
	if err := p.tx.QueryRow(ctx, "SELECT current_setting('jit')").Scan(&jit); err != nil ||
		jit != "off" {
		t.Fatalf("jit after the denied read = %q (%v), want off in a live transaction",
			jit, err)
	}
	if err := p.run(ctx, p.catalogSteps()[0]); err != nil {
		t.Fatalf("index step: %v", err)
	}
	if c := checkStatus(*p.report, RuleInvalidIndex); c.Status != CheckFinding {
		t.Fatalf("invalid-index check = %+v, want a finding, not degraded", c)
	}
	it := reportItem(t, p.report, RuleInvalidIndex, s+".t_v")
	if !strings.Contains(it.Caveat, "pg_stat_progress_create_index could not be read") ||
		!strings.Contains(it.Caveat, "permission denied") {
		t.Fatalf("caveat %q, want the denied read of the builds", it.Caveat)
	}
}

// setRolePool is a pool on admin's database whose sessions run as role.
func setRolePool(t *testing.T, ctx context.Context, admin *pgxpool.Pool,
	role string) *pgxpool.Pool {
	t.Helper()
	cfg := admin.Config().Copy()
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET ROLE "+pgx.Identifier{role}.Sanitize())
		return err
	}
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pool as %s: %v", role, err)
	}
	t.Cleanup(p.Close)
	return p
}
