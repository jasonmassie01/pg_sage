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

// The rollback hook runs after page one's locks are gone, before page two.
// Commit the critical replacement before setval lowers the other sequence.
// A reader combining the two low values would miss every committed state.
func TestFirstLookSequenceReleasedPageReplacement(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	dsn := testdb.CreateDatabase(t, "firstlook_replaced")
	observer, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	const setup = movingDefaultFixture + `;
		ALTER TABLE a_move.child ALTER COLUMN id DROP DEFAULT;
		SELECT setval('a_move.q0001', 1), setval('a_move.q1001', 9000000000000000000)`
	if _, err := observer.Exec(ctx, setup); err != nil {
		t.Fatal(err)
	}
	const high = 9000000000000000000
	before := requireSequencePair(t, ctx, observer, 1, high)
	const ddl = `BEGIN;
		DROP SEQUENCE a_move.q0001;
		CREATE SEQUENCE a_move.q0001 AS bigint;
		SELECT setval('a_move.q0001', 9000000000000000000);
		COMMIT;
		SELECT setval('a_move.q1001', 1)`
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
	if tr.err != nil || !tr.changed || tr.rows != 1001 || !slices.Equal(tr.held, []int{1000, 1}) {
		t.Fatalf("replaced = %t, rows %d, locks %v, error %v", tr.changed, tr.rows, tr.held, tr.err)
	}
	after := requireSequencePair(t, ctx, observer, high, 1)
	if before[0] == after[0] || before[1] != after[1] {
		t.Fatalf("only q0001 should change OID: %v -> %v", before, after)
	}
	c := checkStatus(*p.report, RuleSequenceRunway)
	if c.Status != CheckDegraded || len(p.report.Items) != 0 || strings.TrimSpace(c.Note) == "" ||
		strings.Contains(c.Note, "timeout") {
		t.Fatalf("a released sequence was replaced while one was always critical: %+v", *p.report)
	}
}

func requireSequencePair(t *testing.T, ctx context.Context, c *pgx.Conn, a, b int64) [2]uint32 {
	t.Helper()
	const sql = `SELECT 'a_move.q0001'::regclass::oid, 'a_move.q1001'::regclass::oid,
		pg_catalog.pg_sequence_last_value('a_move.q0001'::regclass),
		pg_catalog.pg_sequence_last_value('a_move.q1001'::regclass)`
	var ids [2]uint32
	var first, last int64
	err := c.QueryRow(ctx, sql).Scan(&ids[0], &ids[1], &first, &last)
	if err != nil || first != a || last != b {
		t.Fatalf("sequence values = %d/%d, want %d/%d, error %v", first, last, a, b, err)
	}
	return ids
}
