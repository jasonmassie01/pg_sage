package rubric

import (
	"strings"
	"testing"
)

// The live loader uses independent statements. No shared Go state across readers.
func TestGradeAllCategoriesBeforeCappingCitations(t *testing.T) {
	p, ctx := livePool(t)
	execAll(t, ctx, p, `DELETE FROM sage.findings`,
		`INSERT INTO sage.findings(category,severity,title,detail,object_identifier)
   SELECT 'query_regression', CASE WHEN g=2001 THEN 'critical' ELSE 'info' END,
   'test','{}', g::text FROM generate_series(1,2001) g`,
		`INSERT INTO sage.findings(category,severity,title,detail)
   VALUES ('wal_archive_failing','critical','wal','{}')`)
	t.Cleanup(func() { execAll(t, ctx, p, "DELETE FROM sage.findings") })
	in := (&DBLoader{Pool: p, Database: "orders"}).findings(ctx)
	for category, total := range map[string]int64{"query_regression": 2001, "wal_archive_failing": 1} {
		got := findingResult(in, category)
		if got.Status != StatusFail || got.Total != total || len(got.Evidence) > 8 ||
			len(got.Evidence) == 0 || got.Worst != "critical" {
			t.Fatalf("lost critical %s: %+v", category, got)
		}
	}
}

func TestReceiptScopeAndExpiry(t *testing.T) {
	p, ctx := livePool(t)
	l := &DBLoader{Database: "orders", Pool: p, CostRates: true}
	execAll(t, ctx, p, `DELETE FROM sage.review_producer_receipt`,
		`INSERT INTO sage.review_producer_receipt
   (database_name,category,version,state,started_at,finished_at,expires_at,uncovered)
   VALUES ('orders','temp_spill','cycle/1','success',now(),now(),now()+interval '1h',0),
    ('hidden','query_regression','cycle/1','success',now(),now(),now()+interval '1h',0)`)
	t.Cleanup(func() { execAll(t, ctx, p, "DELETE FROM sage.review_producer_receipt") })
	in := l.findings(ctx)
	if findingResult(in, "temp_spill").Status != StatusPass ||
		findingResult(in, "query_regression").Status != StatusUnknown ||
		findingResult(in, "instance_rightsize").Status != StatusUnknown {
		t.Fatalf("receipt not scoped: %+v", in)
	}
	for _, state := range []string{"partial", "failed", "disabled", "stale"} {
		sql := `UPDATE sage.review_producer_receipt SET state=$1`
		if state == "stale" {
			sql = `UPDATE sage.review_producer_receipt SET
    expires_at=now()-interval '1 minute',state='success' WHERE $1::text='stale'`
		}
		if _, err := p.Exec(ctx, sql, state); err != nil {
			t.Fatal(err)
		}
		got := findingResult(l.findings(ctx), "temp_spill")
		if got.Status != StatusUnknown || !strings.Contains(got.Reason, state) {
			t.Fatalf("%s: %+v", state, got)
		}
	}
}
