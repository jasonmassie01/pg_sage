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

type sequenceLockKey struct{}

// The observer has its own connection outside the one-slot reader pool.
// TraceQueryEnd runs synchronously before the reader can end its transaction.
type sequenceLockTrace struct {
	observer *pgx.Conn
	held     []int
	rows     int64
	err      error
}

func (tr *sequenceLockTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_sequence_last_value") {
		return context.WithValue(ctx, sequenceLockKey{}, true)
	}
	return ctx
}

func (tr *sequenceLockTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn,
	data pgx.TraceQueryEndData) {
	if ctx.Value(sequenceLockKey{}) == nil || tr.err != nil {
		return
	}
	if data.Err != nil {
		tr.err = data.Err
		return
	}
	const locks = `SELECT count(DISTINCT l.relation)
		FROM pg_catalog.pg_locks l JOIN pg_catalog.pg_class c ON c.oid = l.relation
		WHERE l.pid = $1 AND l.granted AND l.locktype = 'relation' AND c.relkind = 'S'
		  AND l.database = (SELECT oid FROM pg_catalog.pg_database
		                    WHERE datname = current_database())`
	var n int
	tr.err = tr.observer.QueryRow(ctx, locks, conn.PgConn().PID()).Scan(&n)
	tr.held = append(tr.held, n)
	tr.rows += data.CommandTag.RowsAffected()
}

func TestFirstLookSequenceLocks(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dsn := testdb.CreateDatabase(t, "firstlook_locks")
	observer, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	if _, err := observer.Exec(ctx, sequenceBoundsFixture); err != nil {
		t.Fatal(err)
	}
	// The last page must contribute a finding, even after a full unused first page.
	const finalValue = "SELECT setval('b_bounds.q0001', 9000000000000000000)"
	if _, err := observer.Exec(ctx, finalValue); err != nil {
		t.Fatal(err)
	}
	tr := &sequenceLockTrace{observer: observer}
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
	checkSequenceLockResults(t, tr, *p.report)
	if err := p.run(ctx, step{rules: []string{RuleTableBloat}, fn: p.bloat}); err != nil {
		t.Fatal(err)
	}
	if c := checkStatus(*p.report, RuleTableBloat); c.Status != CheckOK {
		t.Errorf("next step after sequence reads = %+v, want a usable transaction", c)
	}
	p.close()
	reuse, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	if err := pool.Ping(reuse); err != nil {
		t.Fatalf("reader did not return the single pool slot: %v", err)
	}
}

func checkSequenceLockResults(t *testing.T, tr *sequenceLockTrace, r Report) {
	t.Helper()
	if tr.err != nil || tr.rows != 2001 || len(tr.held) < 3 {
		t.Fatalf("read %d raw rows, locks %v, error %v, checks %+v", tr.rows, tr.held, tr.err,
			r.Checks)
	}
	if slices.Min(tr.held) < 1 || slices.Max(tr.held) > 1000 {
		t.Errorf("sequence relation locks after each page = %v, want 1 to 1000", tr.held)
	}
	c := checkStatus(r, RuleSequenceRunway)
	if c.Status != CheckFinding || c.Truncated || len(r.Items) != 3 {
		t.Fatalf("sequence check = %+v, want three complete findings, got %+v", c, r.Items)
	}
	for i, name := range []string{"a_bounds.q1001", "a_bounds.q2000", "b_bounds.q0001"} {
		item := r.Items[i]
		if item.Rule != RuleSequenceRunway || item.Severity != SeverityCritical || item.Object != name {
			t.Errorf("finding %d = %+v, want critical sequence %s", i, item, name)
		}
	}
}

// Only the final role lookup fails. The sequence read and the PostgreSQL
// error both go through a real read-only transaction.
type sequenceRoleErrorTx struct {
	pgx.Tx
	triggered bool
}

func (tx *sequenceRoleErrorTx) QueryRow(ctx context.Context, q string, args ...any) pgx.Row {
	if q == tag+"SELECT current_user::text" {
		tx.triggered = true
		return tx.Tx.QueryRow(ctx, "SELECT (1 / 0)::text")
	}
	return tx.Tx.QueryRow(ctx, q, args...)
}

func TestFirstLookSequenceRoleFailure(t *testing.T) {
	pool, ctx := livePool(t)
	s := seedSchema(t, ctx, pool, "fl_role_error_",
		"CREATE SEQUENCE {s}.near MAXVALUE 100",
		"SELECT setval('{s}.near', 99)",
		"CREATE SEQUENCE {s}.hidden",
		"GRANT USAGE ON SCHEMA {s} TO pg_monitor",
		"GRANT SELECT ON SEQUENCE {s}.near TO pg_monitor")
	r := &Report{Items: []Item{{Rule: RuleXIDRunway, Object: "earlier"}}}
	p := &pass{pool: pool, opts: testOptions("app").withDefaults(), report: r}
	defer p.close()
	if err := p.open(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := p.tx.Exec(ctx, "SET LOCAL ROLE pg_monitor"); err != nil {
		t.Fatal(err)
	}
	seqs, err := readSequences(ctx, p.tx)
	if err != nil {
		t.Fatal(err)
	}
	items, unreadable := SequenceRunway(seqs, p.opts.Thresholds)
	if unreadable == 0 || findItem(Report{Items: items}, RuleSequenceRunway, s+".near") == nil {
		t.Fatalf("expected an unreadable sequence and a finding before injection, got %+v", seqs)
	}
	tx := &sequenceRoleErrorTx{Tx: p.tx}
	p.tx = tx
	if err := p.run(ctx, step{rules: []string{RuleSequenceRunway}, fn: p.sequences}); err != nil {
		t.Fatal(err)
	}
	c := checkStatus(*r, RuleSequenceRunway)
	if !tx.triggered || c.Status != CheckDegraded || !strings.Contains(c.Note, "22012") {
		t.Fatalf("failed role lookup = %+v, injected = %t", c, tx.triggered)
	}
	if len(r.Items) != 1 || r.Items[0].Object != "earlier" {
		t.Errorf("failed sequence check changed earlier report items: %+v", r.Items)
	}
}
