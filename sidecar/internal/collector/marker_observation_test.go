package collector

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const markerSQL = "SELECT count(*) AS fl08_marker FROM text_w"

type markerRead struct {
	present, found     bool
	entries, displaced int64
}

// Only the existing disposable fixtures are used. No reset, writes or
// extension changes in the observation. The background statements execute
// on a third synthetic database, never on either measurement database.
func TestCrossDatabaseStatementRetention(t *testing.T) {
	ctx := t.Context()
	shared := textTestDB(t, ctx)
	other := textTestDB(t, ctx)
	alone := exclusiveTextTestDB(t, "statement retention while another database is busy")
	var first, second string
	if err := shared.QueryRow(ctx, "SELECT current_database()").Scan(&first); err != nil {
		t.Fatal(err)
	}
	if err := other.QueryRow(ctx, "SELECT current_database()").Scan(&second); err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("duplicate measurement database")
	}
	max := measuredLimit(t, other)
	before := seedProbe(t, shared)
	control := seedProbe(t, alone)
	churnQueries(t, other, 2*max)
	after := readProbe(t, shared)
	quiet := readProbe(t, alone)
	t.Logf("EVIDENCE max=%d shared %v -> %v isolated %v -> %v", max, before, after, control, quiet)
	if after.displaced <= before.displaced {
		t.Error("did not exercise eviction")
	}
	if after.present != after.found {
		t.Error("collector and direct observation disagree")
	}
	if !quiet.present || !quiet.found || quiet.displaced != control.displaced {
		t.Error("isolated control lost its measurement")
	}
	if !after.found {
		t.Error("seeded statement no longer visible in shared fixture")
	}
}

func measuredLimit(t *testing.T, p *pgxpool.Pool) int {
	t.Helper()
	var max int
	const sql = "SELECT current_setting('pg_stat_statements.max')::int"
	if err := p.QueryRow(t.Context(), sql).Scan(&max); err != nil || max < 100 || max > 100000 {
		t.Fatalf("statement capacity %d, err %v", max, err)
	}
	return max
}

func seedProbe(t *testing.T, p *pgxpool.Pool) markerRead {
	t.Helper()
	var count int
	if err := p.QueryRow(t.Context(), markerSQL).Scan(&count); err != nil || count != 2000 {
		t.Fatalf("marker rows %d err %v", count, err)
	}
	r := readProbe(t, p)
	if !r.present || !r.found {
		t.Fatalf("missing initial observation %v", r)
	}
	return r
}

func readProbe(t *testing.T, p *pgxpool.Pool) markerRead {
	t.Helper()
	ctx := t.Context()
	c := schemaCollector(p, "")
	c.refreshCapabilities(ctx)
	qs, err := c.collectQueries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var result markerRead
	for _, q := range qs {
		result.found = result.found || strings.Contains(q.Query, "fl08_marker")
	}
	const sql = `SELECT EXISTS (SELECT FROM pg_stat_statements
 WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database())
 AND query=$1)`
	if err := p.QueryRow(ctx, sql, markerSQL).Scan(&result.present); err != nil {
		t.Fatal(err)
	}
	u, err := c.readStatStatementsUsage(ctx, true)
	if err != nil || u == nil {
		t.Fatalf("usage unavailable %v", err)
	}
	result.entries, result.displaced = int64(u.Entries), int64(u.Dealloc)
	return result
}

func churnQueries(t *testing.T, p *pgxpool.Pool, n int) {
	t.Helper()
	// Parameterized SELECTs with distinct expression trees. Literal changes alone
	// would collapse into one statistics entry. The operator alphabet is fixed.
	for base := 0; base < n; base += 250 {
		var b pgx.Batch
		for i := base; i < min(base+250, n); i++ {
			var s strings.Builder
			s.WriteString("SELECT $1::int")
			for bit := 0; bit < 18; bit++ {
				if i&(1<<bit) == 0 {
					s.WriteString(" + $1")
				} else {
					s.WriteString(" - $1")
				}
			}
			b.Queue(s.String(), 1)
		}
		if err := p.SendBatch(t.Context(), &b).Close(); err != nil {
			t.Fatalf("batch %d: %v", base, err)
		}
	}
}
