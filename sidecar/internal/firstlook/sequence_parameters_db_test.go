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

// A second timing for the same ALTER. The value transaction has already
// opened and inspected its settings, but has yet to take the sequence lock.
type changeBeforeValue struct{ *sequenceChangeTrace }

func (tr changeBeforeValue) TraceQueryStart(ctx context.Context, c *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	if !tr.changed && tr.err == nil && len(tr.held) == 1 &&
		strings.Contains(data.SQL, "pg_sequence_last_value") {
		tr.changed = true
		ddlCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, tr.err = tr.observer.Exec(ddlCtx, tr.ddl)
	}
	return tr.sequenceLockTrace.TraceQueryStart(ctx, c, data)
}

func (tr changeBeforeValue) TraceQueryEnd(ctx context.Context, c *pgx.Conn,
	data pgx.TraceQueryEndData) {
	// Observe page locks without firing the earlier, post-rollback hook.
	tr.sequenceLockTrace.TraceQueryEnd(ctx, c, data)
}

type sequenceParameters struct {
	min, max, increment, last int64
	cycle                     bool
}

func TestFirstLookSequenceParameters(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	dsn := testdb.CreateDatabase(t, "firstlook_restart")
	observer, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	if _, err := observer.Exec(ctx, movingDefaultFixture); err != nil {
		t.Fatal(err)
	}
	const unbind = "ALTER TABLE a_move.child ALTER COLUMN id DROP DEFAULT"
	if _, err := observer.Exec(ctx, unbind); err != nil {
		t.Fatal(err)
	}
	// Every committed state is critical. The old ascending range paired
	// with 99 or a descending value of 100 would appear almost empty.
	for _, tc := range []struct {
		name, ddl string
		late      bool
		want      sequenceParameters
	}{
		{"maximum", `ALTER SEQUENCE a_move.q1001 MAXVALUE 100 RESTART WITH 99;
			SELECT nextval('a_move.q1001')`, false, sequenceParameters{1, 100, 1, 99, false}},
		{"late_maximum", `ALTER SEQUENCE a_move.q1001 MAXVALUE 100 RESTART WITH 99;
			SELECT nextval('a_move.q1001')`, true, sequenceParameters{1, 100, 1, 99, false}},
		{"direction", `ALTER SEQUENCE a_move.q1001 INCREMENT BY -1 START WITH 10000
			RESTART WITH 100; SELECT nextval('a_move.q1001')`,
			true, sequenceParameters{1, 10000, -1, 100, false}},
		{"storage_only", `ALTER SEQUENCE a_move.q1001 RESTART WITH 9700;
			SELECT nextval('a_move.q1001')`, true, sequenceParameters{1, 10000, 1, 9700, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &sequenceChangeTrace{sequenceLockTrace: sequenceLockTrace{observer: observer},
				ddl: tc.ddl}
			checkSequenceRestart(t, ctx, dsn, tr, tc.late, tc.want)
		})
	}
}

func checkSequenceRestart(t *testing.T, ctx context.Context, dsn string, tr *sequenceChangeTrace,
	late bool, want sequenceParameters) {
	t.Helper()
	const start = `ALTER SEQUENCE a_move.q1001 INCREMENT BY 1 MINVALUE 1 MAXVALUE 10000
		START WITH 1 RESTART WITH 9900 NO CYCLE; SELECT nextval('a_move.q1001')`
	if _, err := tr.observer.Exec(ctx, start); err != nil {
		t.Fatal(err)
	}
	before := sequenceParameters{1, 10000, 1, 9900, false}
	oid, node := requireSequenceParameters(t, ctx, tr.observer, before)
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = tr
	if late {
		cfg.ConnConfig.Tracer = changeBeforeValue{tr}
	}
	pool := warmSingleConnConfig(t, ctx, cfg)
	p := &pass{pool: pool, opts: testOptions("app").withDefaults(), report: &Report{}}
	defer p.close()
	if err := p.run(ctx, step{rules: []string{RuleSequenceRunway}, fn: p.sequences}); err != nil {
		t.Fatal(err)
	}
	if tr.err != nil || !tr.changed || len(tr.held) == 0 || slices.Max(tr.held) > 1000 {
		t.Fatalf("ALTER ran = %t, locks = %v, error = %v", tr.changed, tr.held, tr.err)
	}
	newOID, newNode := requireSequenceParameters(t, ctx, tr.observer, want)
	if newOID != oid || newNode == node {
		t.Fatalf("expected same OID and new storage, got %d/%d -> %d/%d", oid, node, newOID, newNode)
	}
	check := checkStatus(*p.report, RuleSequenceRunway)
	if check.Status == CheckDegraded && len(p.report.Items) == 0 &&
		strings.TrimSpace(check.Note) != "" && !strings.Contains(check.Note, "timeout") {
		return
	}
	item := findItem(*p.report, RuleSequenceRunway, "a_move.q1001")
	if check.Status != CheckFinding || len(p.report.Items) != 1 || item == nil ||
		item.Severity != SeverityCritical || item.Object != "a_move.q1001" ||
		!strings.Contains(item.Detail, "last_value 9900, limit 10000:") {
		t.Errorf("mixed sequence storage or bounds across ALTER: %+v", *p.report)
	}
}

func requireSequenceParameters(t *testing.T, ctx context.Context, conn *pgx.Conn,
	want sequenceParameters) (uint32, uint32) {
	t.Helper()
	const sql = `SELECT c.oid, c.relfilenode, s.seqmin, s.seqmax, s.seqincrement,
		pg_catalog.pg_sequence_last_value(c.oid::regclass), s.seqcycle
		FROM pg_catalog.pg_sequence s JOIN pg_catalog.pg_class c ON c.oid = s.seqrelid
		WHERE c.oid = 'a_move.q1001'::regclass`
	var oid, node uint32
	var got sequenceParameters
	err := conn.QueryRow(ctx, sql).Scan(&oid, &node, &got.min, &got.max, &got.increment,
		&got.last, &got.cycle)
	if err != nil || got != want || oid == 0 || node == 0 {
		t.Fatalf("committed sequence %d/%d = %+v, want %+v, error %v", oid, node, got, want, err)
	}
	return oid, node
}
