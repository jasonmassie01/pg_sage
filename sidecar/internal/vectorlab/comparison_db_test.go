package vectorlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

func compareCommand(t *testing.T, m Manifest, flag bool, want int) []byte {
	t.Helper()
	var out, diagnostic bytes.Buffer
	args := []string{"--manifest", writeManifest(t, m)}
	if flag {
		args = append(args, "--compare-planner")
	}
	exit := Command(t.Context(), args, testdb.SkipUnlessLive(t), &out, &diagnostic)
	if exit != want || diagnostic.Len() != 0 || out.Len() == 0 {
		t.Fatalf("vector-lab exit %d, want %d: %s", exit, want, diagnostic.String())
	}
	return out.Bytes()
}

func shortCatalog(t *testing.T, p *pgxpool.Pool) Manifest {
	t.Helper()
	m := liveManifest(fmt.Sprintf("planner_%d", time.Now().UnixNano()))
	m.Repeats = 8
	createTable(t, p, pgx.Identifier{m.Schema, m.Table}.Sanitize(),
		"CREATE TABLE $T (id int PRIMARY KEY, embedding vector(2))",
		"INSERT INTO $T SELECT i, ('['||i||',0]')::vector FROM generate_series(1,100) i",
		"ANALYZE $T")
	return m
}

func TestPlannerComparisonLegacyBaseline(t *testing.T) {
	p := testPool(t)
	m := seedVectors(t, p)
	var old Report
	if err := json.Unmarshal(compareCommand(t, m, false, 0), &old); err != nil {
		t.Fatal(err)
	}
	if old.FormatVersion != 2 || old.Recommendation != "balanced" ||
		old.ExactP95MS <= 0 || old.AutoApply || len(old.Variants) != 1 {
		t.Fatalf("legacy qualification changed: %+v", old)
	}
	t.Logf("legacy recommendation %s, exact %.4f ms, candidate %.4f ms, %d trials",
		old.Recommendation, old.ExactP95MS, old.Variants[0].P95MS, m.Repeats*len(m.Queries))
}

func TestPlannerComparisonCLIKeepsAnOrdinaryScan(t *testing.T) {
	p := testPool(t)
	m := shortCatalog(t, p)
	r := readCompared(t, compareCommand(t, m, true, 0))
	c := r.Comparison
	if r.Recommendation != "" || c.Decision != "keep_current" || !c.Current.Qualified ||
		c.Current.P95 <= 0 || c.Current.Recall != 1 || c.Trials != 24 ||
		r.Variants[0].Qualified || !contains(r.Variants[0].Reasons, "hnsw_not_used") {
		t.Fatalf("ordinary scan was not scored independently: %+v", r)
	}
	for _, q := range c.Current.Queries {
		if q.Truth != 2 || q.Underfilled != 0 || !contains(q.Kinds, "seq_scan") {
			t.Fatalf("ordinary scan misreported: %+v", q)
		}
	}
	t.Logf("keep current on small catalog, current p95 %.4f ms", c.Current.P95)
}

func TestPlannerComparisonCLITryRepairOnSelectiveFilter(t *testing.T) {
	p := testPool(t)
	m := selectiveManifest(t, p)
	m.Repeats = 8
	r := readCompared(t, compareCommand(t, m, true, 0))
	c := r.Comparison
	if c.Decision != "try_variant" || r.Recommendation != "wide" || c.Current.Qualified ||
		!contains(c.Current.Reasons, "underfilled") || !r.Variants[1].Qualified ||
		r.Variants[1].Diff.Recovered < 2 || r.Variants[1].Diff.Worse != 0 {
		t.Fatalf("failed to identify an actual retrieval improvement: %+v", r)
	}
	t.Logf("repair current min recall %.3f at %.4f ms, wide saved %.4f ms, repaired %d",
		c.Current.Recall, c.Current.P95, r.Variants[1].Diff.Savings, r.Variants[1].Diff.Recovered)
}

func TestPlannerComparisonCLIInconclusiveAndBudget(t *testing.T) {
	p := testPool(t)
	m := shortCatalog(t, p)
	m.Repeats = 2
	cmp, err := enablePlanner(m)
	if err != nil {
		t.Fatal(err)
	}
	r := readCompared(t, compareCommand(t, cmp, false, 2))
	if r.Comparison.Decision != "inconclusive" || r.Recommendation != "" || r.Comparison.Trials != 6 {
		t.Fatalf("tiny sample gave direction: %+v", r)
	}
	m.Queries = make([]Query, 200)
	for i := range m.Queries {
		m.Queries[i] = Query{ID: fmt.Sprint(i), Vector: []float64{1, 2}}
	}
	m.Repeats = 20
	var out, diag bytes.Buffer
	exit := Command(t.Context(), []string{"--manifest", writeManifest(t, m), "--compare-planner"},
		"postgres://SECRET@%broken", &out, &diag)
	if exit != 1 || out.Len() != 0 || !strings.Contains(diag.String(), "10000") ||
		strings.Contains(diag.String(), "SECRET") {
		t.Fatalf("budget must fail before connecting: %d %s", exit, diag.String())
	}
}

func TestPlannerComparisonDoesNotLeakScanControls(t *testing.T) {
	p := testPool(t)
	m := seedVectors(t, p)
	m.Repeats = 8
	m, err := enablePlanner(m)
	if err != nil {
		t.Fatal(err)
	}
	cfg := p.Config().Copy()
	cfg.MaxConns = 1
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET enable_indexscan=off; SET hnsw.ef_search=17")
		return err
	}
	client, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	r, err := Run(t.Context(), client, m)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	result := readCompared(t, b)
	c := result.Comparison
	if c.Decision != "keep_current" || c.Current.Settings.EFSearch != 17 ||
		!c.Current.Qualified || result.Variants[0].Qualified || r.Recommendation != "" {
		t.Fatalf("client preferences overridden: %+v", result)
	}
	for _, q := range c.Current.Queries {
		if len(q.Kinds) != 1 || q.Kinds[0] != "seq_scan" {
			t.Fatalf("changed planner: %v", q.Kinds)
		}
	}
	var scan, ef, read string
	err = client.QueryRow(t.Context(), `SELECT current_setting('enable_indexscan'),
		current_setting('hnsw.ef_search'),current_setting('transaction_read_only')`).
		Scan(&scan, &ef, &read)
	if err != nil || scan != "off" || ef != "17" || read != "off" ||
		client.Stat().AcquiredConns() != 0 {
		t.Fatalf("changed session: %q %q %q %v", scan, ef, read, err)
	}
}

func TestPlannerComparisonAbortsWithoutLeakingErrors(t *testing.T) {
	p := testPool(t)
	m := shortCatalog(t, p)
	m, err := enablePlanner(m)
	if err != nil {
		t.Fatal(err)
	}
	m.FilterColumns = []string{"id"}
	for i := range m.Queries {
		m.Queries[i].Filters = []string{"SECRET NONNUMERIC FILTER"}
	}
	r, err := Run(t.Context(), p, m)
	if err == nil || strings.Contains(err.Error(), "SECRET") || r.Recommendation != "" ||
		r.FormatVersion != 0 || p.Stat().AcquiredConns() != 0 {
		t.Fatalf("failed comparison leaked evidence or state: %+v %v", r, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Run(ctx, p, m); !errors.Is(err, context.Canceled) {
		t.Fatal("lost cancellation")
	}
}
