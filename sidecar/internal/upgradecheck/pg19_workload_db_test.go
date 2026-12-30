package upgradecheck

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	workload19Count = "SELECT count(*) FROM public.report_orders WHERE order_id <= $1"
	workload19Sum   = "SELECT sum(order_id) FROM public.report_orders"
)

// Use the same statement for empty, partial and complete results. The
// aggregate returns one row for each call regardless of the count.
func workload19Sample(t *testing.T, d liveDB) TopQuery {
	t.Helper()
	d.exec(t, "CREATE EXTENSION pg_stat_statements WITH SCHEMA public",
		`CREATE TABLE public.report_orders AS
         SELECT n AS order_id FROM generate_series(1, 16384) AS series(n)`)
	cases := []struct{ ceiling, want int }{
		{0, 0}, {7, 7}, {16384, 16384}, {16385, 16384},
	}
	for _, tc := range cases {
		var n int
		err := d.pool.QueryRow(d.ctx, workload19Count, tc.ceiling).Scan(&n)
		if err != nil || n != tc.want {
			t.Fatalf("orders through %d = %d, %v, want %d", tc.ceiling, n, err, tc.want)
		}
	}

	// A second query makes the one-result limit observable.
	var sum int64
	err := d.pool.QueryRow(d.ctx, workload19Sum).Scan(&sum)
	if err != nil || sum != 16384*16385/2 {
		t.Fatalf("order ID sum = %d, %v, want %d", sum, err, 16384*16385/2)
	}

	// Measure the ID here. It can differ across databases and releases.
	var id, calls, rows int64
	var ms float64
	err = d.pool.QueryRow(d.ctx, `SELECT s.queryid, s.calls, s.rows, s.total_exec_time
        FROM public.pg_stat_statements AS s
        WHERE s.dbid = (SELECT oid FROM pg_catalog.pg_database
                        WHERE datname = current_database())
          AND s.query = $1`, workload19Count).Scan(&id, &calls, &rows, &ms)
	if err != nil {
		t.Fatalf("read fixture sample from preloaded pg_stat_statements: %v", err)
	}
	if id == 0 || calls != int64(len(cases)) || rows != calls || ms <= 0 {
		t.Fatalf("sample id %d, %d calls, %d rows, %g ms, want four calls and rows",
			id, calls, rows, ms)
	}
	return TopQuery{QueryID: id, Text: workload19Count}
}

func TestPG19WorkloadStatementReaders(t *testing.T) {
	d := newDB(t, "")
	top := PostgresTopQueries(d.pool)
	if qs, err := top(d.ctx, 1); !errors.Is(err, ErrNoStatementTexts) || len(qs) != 0 {
		t.Fatalf("before installation got %d queries, %v, want unavailable", len(qs), err)
	}
	want := workload19Sample(t, d)
	for _, limit := range []int{0, MaxRehearsalQueries + 1} {
		qs, err := top(d.ctx, limit)
		if err != nil || len(qs) > MaxRehearsalQueries || !slices.Contains(qs, want) ||
			!slices.ContainsFunc(qs, func(q TopQuery) bool {
				return q.Text == workload19Sum && q.QueryID != 0 && q.QueryID != want.QueryID
			}) {
			t.Fatalf("limit %d returned %d entries, %v, want sum and query %d within %d",
				limit, len(qs), err, want.QueryID, MaxRehearsalQueries)
		}
	}
	one, err := top(d.ctx, 1)
	if err != nil || len(one) != 1 || one[0].QueryID == 0 || one[0].Text == "" {
		t.Fatalf("limit one returned %d entries, %v, want a single statement", len(one), err)
	}
	// The readers can add statements of their own. Match the measured ID
	// without assuming that wall-clock time puts it first.
	opts := pgx.TxOptions{AccessMode: pgx.ReadOnly}
	err = pgx.BeginTxFunc(d.ctx, d.pool, opts, func(tx pgx.Tx) error {
		ids := liveTopQueries(d.ctx, tx)
		if !slices.Contains(ids, want.QueryID) || len(ids) > maxPostUpgradeTargets {
			t.Fatalf("post-upgrade targets %v, want query %d", ids, want.QueryID)
		}
		shares, total, err := readTableShares(d.ctx, tx)
		if err != nil {
			return err
		}
		if total != 1 || len(shares) != 1 || shares[0].Table != "public.report_orders" ||
			!slices.Contains(shares[0].QueryIDs, want.QueryID) ||
			!(shares[0].Share > 0 && shares[0].Share <= 1) {
			t.Fatalf("shares %+v, total %d, want orders and query %d", shares, total, want.QueryID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read query-time shares: %v", err)
	}
}

func TestPG19WorkloadPrepareQueries(t *testing.T) {
	t.Parallel()
	if qs := prepareQueries(nil, 18, 19); len(qs) != 0 {
		t.Fatalf("no statements produced %d comparisons", len(qs))
	}
	top := []TopQuery{
		{QueryID: 17, Text: workload19Count},
		{QueryID: 18, Text: workload19Sum},
	}
	for _, source := range []int{14, 15, 16, 17, 18} {
		qs := prepareQueries(top, source, 19)
		if len(qs) != len(top) {
			t.Fatalf("PG%d to 19 prepared %d statements, want two", source, len(qs))
		}
		for i, q := range qs {
			if q.QueryID != top[i].QueryID || q.Text != top[i].Text {
				t.Fatalf("PG%d statement %d changed identity or text", source, i)
			}
			if i == 0 && source < 16 {
				if q.Status != QueryNotComparable || !strings.Contains(q.Reason, "PG16") ||
					!strings.Contains(q.Reason, "target PG19") {
					t.Fatalf("PG%d parameterized statement = %+v, want PG16 limit", source, q)
				}
			} else if q.Status != QueryCompared || q.Reason != "" {
				t.Fatalf("PG%d statement %d = %+v, want comparable", source, i, q)
			}
		}
	}
}

func TestPG19WorkloadTextBoundary(t *testing.T) {
	t.Parallel()
	// Only the report text is shortened. These SELECTs stay in memory.
	const limit = 2000
	const start = "SELECT '"
	const end = "界'"
	exact := start + strings.Repeat("x", limit-len(start)-len(end)) + end
	for _, extra := range []int{0, 1, 2, 3} {
		text := start + strings.Repeat("x", limit-len(start)-len(end)+extra) + end
		top := []TopQuery{{QueryID: 91, Text: text}}
		got := prepareQueries(top, 18, 19)
		want := exact
		if extra == 1 {
			want = text[:limit] // the full rune fits, the closing quote does not
		}
		if extra >= 2 {
			want = strings.TrimSuffix(text, end)
		}
		if len(got) != 1 || got[0].QueryID != 91 || got[0].Status != QueryCompared ||
			!utf8.ValidString(got[0].Text) || got[0].Text != want || top[0].Text != text {
			t.Fatalf("input length %d lost a complete character or exceeded %d bytes",
				len(text), limit)
		}
	}
}

func TestPG19WorkloadPlanComparison(t *testing.T) {
	t.Parallel()
	qs := prepareQueries([]TopQuery{
		{QueryID: 31, Text: workload19Count},
		{QueryID: 32, Text: workload19Sum},
		{QueryID: 33, Text: "SELECT min(order_id) FROM public.report_orders"},
	}, 18, 19)
	if len(qs) != 3 {
		t.Fatalf("prepared %d statements, want three", len(qs))
	}
	// The generic plan has no block measurements. Only its shape changed.
	*before(&qs[0]) = &PlanCapture{PlanHash: "a"}
	*asCutOver(&qs[0]) = &PlanCapture{PlanHash: "b"}
	*afterAnalyze(&qs[0]) = &PlanCapture{PlanHash: "a"}
	*before(&qs[1]) = &PlanCapture{PlanHash: "c", BlocksPerCall: blocks(12)}
	*asCutOver(&qs[1]) = &PlanCapture{PlanHash: "c", BlocksPerCall: blocks(12)}
	*afterAnalyze(&qs[1]) = &PlanCapture{PlanHash: "c", BlocksPerCall: blocks(7)}
	*before(&qs[2]) = &PlanCapture{PlanHash: "d"}
	*asCutOver(&qs[2]) = &PlanCapture{Error: "measurement timed out"}
	*afterAnalyze(&qs[2]) = &PlanCapture{PlanHash: "d"}
	for i := range qs {
		compareCaptures(&qs[i])
	}
	a, b, c := qs[0], qs[1], qs[2]
	if !a.ChangedAsCutOver || a.ChangedAfterAnalyze || a.BlocksDeltaAsCutOver != nil ||
		a.BlocksDeltaAfterAnalyze != nil {
		t.Fatalf("generic comparison = %+v, want recovery without block counts", a)
	}
	if b.PlanChanged() || b.BlocksDeltaAsCutOver == nil || *b.BlocksDeltaAsCutOver != 0 ||
		b.BlocksDeltaAfterAnalyze == nil || *b.BlocksDeltaAfterAnalyze != -5 {
		t.Fatalf("same shape = %+v, want block deltas 0 and -5", b)
	}
	if c.Status != QueryError || c.Reason != "measurement timed out" || c.PlanChanged() {
		t.Fatalf("incomplete comparison = %+v, want measurement error", c)
	}
	var rep RehearsalReport
	summarize(&rep, qs)
	if rep.PlansChanged != 1 || rep.RecoveredAfterAnalyze != 1 || rep.Unchanged != 1 ||
		len(rep.Changed) != 1 || rep.Changed[0].QueryID != 31 ||
		len(rep.NotCompared) != 1 || rep.NotCompared[0].QueryID != 33 {
		t.Fatalf("rehearsal totals = %+v, want one recovered, one unchanged and one error", rep)
	}
}
