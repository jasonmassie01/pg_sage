package executor

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
)

// CHG-04 on real PostgreSQL: an approved index drop is checked against the
// catalog again, so following two pieces of advice never costs the table
// its last copy of an index.

type twinFixture struct {
	pool *pgxpool.Pool
	e    *Executor
}

// newIndexDropFixture is a private database with the example tables, and an
// executor that runs what an operator approves.
func newIndexDropFixture(t *testing.T, statements ...string) twinFixture {
	t.Helper()
	pool, _ := isolatedSageDB(t)
	cfg := config.DefaultConfig()
	cfg.Trust.Level = "advisory"
	e := New(pool, cfg, time.Time{}, func(c, format string, args ...any) {
		t.Logf(c+": "+format, args...)
	})
	withTestStandingGate(e)
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = e.Shutdown(sctx)
	})
	f := twinFixture{pool: pool, e: e}
	f.reset(t, statements...)
	return f
}

// reset starts the next case of a table with new example tables: a private
// database costs seconds.
func (f twinFixture) reset(t *testing.T, statements ...string) {
	t.Helper()
	for _, sql := range append([]string{
		`DROP TABLE IF EXISTS public.lines, public.ev, public.orders, public.customers`,
		`UPDATE sage.findings SET status = 'resolved', resolved_at = now()`,
		`UPDATE sage.action_log SET outcome = 'success' WHERE outcome = 'monitoring'`,
		`CREATE TABLE public.customers (id bigint PRIMARY KEY)`,
		`CREATE TABLE public.orders (id bigint PRIMARY KEY, customer_id bigint NOT NULL
			REFERENCES public.customers (id), status text, code text NOT NULL)`,
	}, statements...) {
		if strings.TrimSpace(sql) != "" {
			mustExec(t, f.pool, context.Background(), sql)
		}
	}
}

func dropStatement(index string) string {
	return `DROP INDEX CONCURRENTLY "public"."` + index + `";`
}

// finding inserts the open finding that proposes to drop index.
func (f twinFixture) finding(t *testing.T, category, index, detail string) int {
	t.Helper()
	var id int
	if err := f.pool.QueryRow(t.Context(), `INSERT INTO sage.findings (category, severity,
		object_type, object_identifier, title, detail, recommendation, recommended_sql,
		rollback_sql, status) VALUES ($1, 'warning', 'index', 'public.' || $2, 'drop ' || $2,
		$3::jsonb, 'drop', $4, COALESCE(pg_get_indexdef(to_regclass('public.' || $2)) || ';', ''),
		'open') RETURNING id`, category, index, detail, dropStatement(index)).
		Scan(&id); err != nil {
		t.Fatalf("insert finding: %v", err)
	}
	return id
}

// approve runs the drop as the approval of operator 1 does.
func (f twinFixture) approve(t *testing.T, findingID int, index string) (int64, error) {
	t.Helper()
	var undo string
	if err := f.pool.QueryRow(t.Context(), `SELECT rollback_sql FROM sage.findings
		WHERE id = $1`, findingID).Scan(&undo); err != nil {
		t.Fatal(err)
	}
	operator := 1
	return f.e.ExecuteManual(t.Context(), findingID, dropStatement(index), undo, &operator)
}

func (f twinFixture) has(t *testing.T, index string) bool {
	t.Helper()
	return regclassExists(t, f.pool, "public."+index)
}

// Accept 1: the two halves of pg_sage once named opposite copies. Both are
// approved; one index goes, the other yes is refused by name.
func TestIndexDrop_TwoCopiesOneAfterTheOther(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX idx_a ON public.orders (status)",
		"CREATE INDEX idx_b ON public.orders (status)")
	dropB := f.finding(t, "duplicate_index", "idx_b",
		`{"drop_index":"public.idx_b","keep_index":"public.idx_a"}`)
	dropA := f.finding(t, "duplicate_index", "idx_a",
		`{"drop_index":"public.idx_a","keep_index":"public.idx_b"}`)
	if _, err := f.approve(t, dropB, "idx_b"); err != nil {
		t.Fatalf("first drop: %v", err)
	}
	_, err := f.approve(t, dropA, "idx_a")
	if err == nil || !strings.Contains(err.Error(),
		"`idx_b` was the copy to keep, and it is gone.") {
		t.Errorf("second drop = %v, want the sentence that names the kept copy", err)
	}
	if !f.has(t, "idx_a") || f.has(t, "idx_b") {
		t.Fatalf("idx_a=%t idx_b=%t, want one copy left (idx_a)", f.has(t, "idx_a"),
			f.has(t, "idx_b"))
	}
}

// Accept 1, at the same moment.
func TestIndexDrop_TwoCopiesAtTheSameTime(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX idx_a ON public.orders (status)",
		"CREATE INDEX idx_b ON public.orders (status)")
	ids := map[string]int{
		"idx_a": f.finding(t, "duplicate_index", "idx_a", `{"keep_index":"public.idx_b"}`),
		"idx_b": f.finding(t, "duplicate_index", "idx_b", `{"keep_index":"public.idx_a"}`),
	}
	errs := map[string]error{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for index, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.approve(t, id, index)
			mu.Lock()
			errs[index] = err
			mu.Unlock()
		}()
	}
	wg.Wait()
	kept, gone := "idx_a", "idx_b"
	if f.has(t, "idx_b") {
		kept, gone = gone, kept
	}
	if !f.has(t, kept) || f.has(t, gone) {
		t.Fatalf("want exactly one copy left: %v", errs)
	}
	status := ManualExecuteStatus(errs[kept])
	refused := status == http.StatusConflict ||
		(status == http.StatusServiceUnavailable && StartHoldCode(errs[kept]) == "other_change")
	if errs[gone] != nil || !refused {
		t.Fatalf("errors = %v, want only the drop of %s refused (409 or 503)", errs, kept)
	}
	// The table's lease answered the slower one. Asked again, it is refused
	// for the reason that lasts.
	_, err := f.approve(t, ids[kept], kept)
	if err == nil || !strings.Contains(err.Error(),
		"`"+gone+"` was the copy to keep, and it is gone.") || !f.has(t, kept) {
		t.Fatalf("second try = %v, want it refused by name", err)
	}
}
