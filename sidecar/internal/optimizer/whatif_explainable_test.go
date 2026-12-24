package optimizer

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// Plan supported searches without executing UPDATE or DELETE. A write
// without a supported predicate must not use a slot.
func TestExplainableQueriesKeepsOnlyPlannableStatements(t *testing.T) {
	qs := []QueryInfo{
		{QueryID: 1, Text: "UPDATE t SET a = 1 WHERE b = $1"},
		{QueryID: 2, Text: "  select a FROM t WHERE b = $1"},
		{QueryID: 3, Text: "INSERT INTO t VALUES ($1)"},
		{QueryID: 4, Text: "WITH x AS (SELECT 1) SELECT * FROM x"},
		{QueryID: 5, Text: "DELETE FROM t WHERE b = $1"},
		{QueryID: 6, Text: ""},
	}
	planned := explainableQueries(qs)
	got := sampleIDs(planned)
	if !slices.Equal(got, []int64{1, 2, 4, 5}) {
		t.Fatalf("explainable = %v, want [1 2 4 5]", got)
	}
	for _, q := range planned {
		isChange := q.QueryID == 1 || q.QueryID == 5
		const search = "select t.ctid from t where b = $1"
		if q.Change != isChange || isChange && strings.ToLower(q.Text) != search {
			t.Errorf("incorrect search plan: %+v", q)
		}
	}
	if len(qs) != 6 || qs[0].QueryID != 1 {
		t.Fatalf("filtering modified the caller's slice: %v", sampleIDs(qs))
	}
}

func TestExplainableQueriesNilAndAllWrites(t *testing.T) {
	if got := explainableQueries(nil); len(got) != 0 {
		t.Fatalf("nil workload filtered to %v", got)
	}
	writes := []QueryInfo{{QueryID: 1, Text: "UPDATE t SET a = 1"}}
	if got := explainableQueries(writes); len(got) != 0 {
		t.Fatalf("a write-only workload kept %v", sampleIDs(got))
	}
}

// With 30 hotter change searches, an explicitly affected read still has
// a slot, and the write searches must not change any row.
func TestHypoPGWritesDoNotCrowdOutReads(t *testing.T) {
	pool := hypopgSessionPool(t)
	settleItems(t)
	h := NewHypoPG(pool, noopLog2)
	var queries []QueryInfo
	for i := 1; i <= 30; i++ {
		queries = append(queries, QueryInfo{QueryID: int64(i), Calls: 1000,
			TotalTimeMs: float64(100000 - i), Text: fmt.Sprintf(
				"UPDATE hypopg_session_test.items SET category = -999 WHERE category=%d", i)})
	}
	queries = append(queries, QueryInfo{QueryID: 500, Calls: 10, TotalTimeMs: 1,
		Text: "SELECT id FROM hypopg_session_test.items WHERE category=42"})
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	rec := Recommendation{DDL: hypoCandidate, AffectedQueryIDs: []int64{500}}
	res, err := h.Validate(ctx, rec, queries)
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if res.Measured != maxWhatIfStatements || res.Failed != 0 ||
		!slices.ContainsFunc(res.costs, func(c readCost) bool { return c.id == 500 }) {
		t.Fatalf("result %+v: expected affected read and bounded search plans", res)
	}
	if res.Improvement < 50 || res.SizeBytes <= 0 {
		t.Fatalf("result %+v: want a large gain on the SELECT and a size", res)
	}
	var changed int
	const query = "SELECT count(*) FROM hypopg_session_test.items WHERE category = -999"
	if err := pool.QueryRow(ctx, query).Scan(&changed); err != nil || changed != 0 {
		t.Fatalf("write searches changed %d rows: %v", changed, err)
	}
	assertHypoPGSessionClean(t, pool)
}
