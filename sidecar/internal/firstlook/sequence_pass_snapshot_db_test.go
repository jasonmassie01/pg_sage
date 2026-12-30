package firstlook

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// A backend PID can stay the same across top-level transactions. Observe
// the reader's virtual transaction from another connection before each read.
type catalogSnapshotTrace struct {
	sequenceLockTrace
	transactions map[string]string
}

func (tr *catalogSnapshotTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn,
	data pgx.TraceQueryStartData) context.Context {
	var label string
	switch data.SQL {
	case relationsSQL:
		label = "header"
	case indexesSQL:
		label = "indexes"
	case xidSQL:
		label = "xid"
	case bloatSQL:
		label = "bloat"
	case testSchemasSQL:
		label = "schemas"
	case extensionsSQL:
		label = "extensions"
	default:
		if !strings.Contains(data.SQL, "/* agent_posture AP-01 */") {
			return tr.sequenceLockTrace.TraceQueryStart(ctx, conn, data)
		}
		label = "posture"
	}
	if tr.err == nil {
		const sql = `SELECT virtualtransaction FROM pg_catalog.pg_locks
			WHERE pid = $1 AND locktype = 'virtualxid' AND mode = 'ExclusiveLock' AND granted`
		var id string
		tr.err = tr.observer.QueryRow(ctx, sql, conn.PgConn().PID()).Scan(&id)
		tr.transactions[label] = id
	}
	return ctx
}

func TestFirstLookSequencePassSnapshot(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	dsn := testdb.CreateDatabase(t, "firstlook_snapshot")
	observer, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	if _, err := observer.Exec(ctx, movingDefaultFixture); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"run", "retry"} {
		t.Run(mode, func(t *testing.T) {
			tr := &catalogSnapshotTrace{
				sequenceLockTrace: sequenceLockTrace{observer: observer},
				transactions:      make(map[string]string),
			}
			cfg, err := pgxpool.ParseConfig(dsn)
			if err != nil {
				t.Fatal(err)
			}
			cfg.ConnConfig.Tracer = tr
			pool := warmSingleConnConfig(t, ctx, cfg)
			checkSnapshotReport(t, ctx, pool, mode)
			if tr.err != nil || tr.rows != 1001 || len(tr.held) < 2 {
				t.Fatalf("reader trace: %v, rows %d, locks %v", tr.err, tr.rows, tr.held)
			}
			want := tr.transactions["header"]
			for _, k := range []string{"indexes", "xid", "bloat", "schemas", "extensions", "posture"} {
				if want == "" || tr.transactions[k] != want {
					t.Fatalf("catalog snapshot changed at %s: %v", k, tr.transactions)
				}
			}
		})
	}
}

func checkSnapshotReport(t *testing.T, ctx context.Context, pool *pgxpool.Pool, mode string) {
	t.Helper()
	opts := postureOptions(t, postureFake{id: "AP-01", sql: `SELECT relname::text
		FROM pg_catalog.pg_class WHERE oid = 'a_move.child'::regclass`})
	rules := []string{RuleInvalidIndex, RuleDuplicateIndex, RuleNeverScannedIndex,
		RuleUnindexedFK, RuleXIDRunway, RuleSequenceRunway, RuleTableBloat, RuleTestSchema,
		RuleMissingExtension, "AP-01"}
	var r Report
	var err error
	if mode == "run" {
		r, err = Run(ctx, pool, opts)
	} else {
		prev := Report{Retryable: rules}
		for _, rule := range rules {
			prev.Checks = append(prev.Checks, Check{Rule: rule, Status: CheckDegraded})
		}
		r, err = Retry(ctx, pool, opts, prev)
	}
	if err != nil || len(r.Checks) != len(rules) {
		t.Fatalf("%s: error %v, checks %+v", mode, err, r.Checks)
	}
	for i, rule := range rules {
		c := r.Checks[i]
		if c.Rule != rule || c.Status == CheckDegraded || c.Retried != (mode == "retry") {
			t.Fatalf("%s check %d = %+v, want completed %s in display order", mode, i, c, rule)
		}
	}
	if findItem(r, RuleSequenceRunway, "a_move.q1001") == nil ||
		findItem(r, "AP-01", "child") == nil {
		t.Fatalf("%s missed the sequence or the posture read: %+v", mode, r.Items)
	}
}
