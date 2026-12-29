//go:build cgo

package migration

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// The fixtures share names deliberately. Isolate them from other migration tests.
func TestReaderHandoffConnected(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "reader_handoff"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	mustExecAll(t, ctx, pool,
		"CREATE SCHEMA billing", "CREATE SCHEMA support",
		"CREATE TABLE public.orders(id integer, region integer)",
		"CREATE TABLE billing.orders(id integer)",
		"CREATE TABLE billing.accounts(id int)",
		"CREATE TABLE support.accounts(id int)",
		"INSERT INTO public.orders SELECT i,i FROM generate_series(1,100) i",
		"INSERT INTO billing.orders SELECT i FROM generate_series(1,20000) i",
		"CREATE UNIQUE INDEX orders_ix ON billing.orders(id)",
		"ANALYZE billing.orders", "ANALYZE public.orders")
	run := func(q string) StatementReview {
		t.Helper()
		r, err := Review(ctx, pool, q, ReviewOptions{})
		if err != nil || len(r.Statements) == 0 {
			t.Fatalf("review %q: %v", q, err)
		}
		return r.Statements[len(r.Statements)-1]
	}
	checkUnboundNames(t, run)
	q := "SET lock_timeout=500;ALTER TABLE billing.orders ADD CONSTRAINT ord_pk " +
		"PRIMARY KEY USING INDEX orders_ix"
	if st := run(q); st.Verdict != VerdictRisky || len(st.Hazards) == 0 ||
		!strings.Contains(strings.ToLower(st.Hazards[0].Description), "scan") {
		t.Errorf("possible scan under exclusive lock missed: %+v", st)
	}
	control := strings.Replace(q, "PRIMARY KEY", "UNIQUE", 1)
	if st := run(control); st.Verdict == VerdictRisky || st.Verdict == VerdictSafe {
		t.Errorf("unique attachment should keep its metadata warning: %+v", st)
	}
	st := run("DROP TABLE public.orders, billing.orders")
	if st.Verdict != VerdictRisky && (st.Status != StatementUnrecognized || st.GuardedRewrite != "") {
		t.Errorf("missed large second table: %+v", st)
	}
}

func checkUnboundNames(t *testing.T, run func(string) StatementReview) {
	t.Helper()
	const tail = " ADD COLUMN IF NOT EXISTS region int NOT NULL"
	for _, name := range []string{"orders", "billing.orders"} {
		st := run("ALTER TABLE " + name + tail)
		if st.GuardedRewrite != "" || st.Verdict == VerdictSafe || len(st.Hazards) == 0 {
			t.Errorf("assumed unproven target: %+v", st)
		}
		for _, h := range st.Hazards {
			if strings.Contains(h.Description, "already exists") {
				t.Errorf("wrong schema evidence: %+v", h)
			}
		}
	}
	st := run("ALTER TABLE public.orders" + tail)
	if len(st.Hazards) != 1 || !strings.Contains(st.Hazards[0].Description, "already exists") {
		t.Errorf("lost proof for named target: %+v", st)
	}
	for _, name := range []string{"accounts", "orders"} {
		st = run("CREATE INDEX ix ON " + name + "(id)")
		if st.GuardedRewrite != "" || st.Verdict == VerdictSafe || len(st.Hazards) == 0 ||
			!strings.Contains(strings.ToLower(st.Note), "schema") {
			t.Errorf("unresolved table needs schema guidance: %+v", st)
		}
		for _, h := range st.Hazards {
			if strings.Contains(strings.ToUpper(h.SafeAlternative), "CREATE INDEX") {
				t.Errorf("executable advice for ambiguous name: %+v", h)
			}
		}
	}
}
