package upgradecheck

import (
	"fmt"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/schema"
)

// The catalog reader runs on the live server. PG19 supplies a previous source
// major in truthTextBrief. The daily and HTTP paths must count the same objects.
func TestDailyEvidenceTotals(t *testing.T) {
	d := keyDatabase(t)
	if err := schema.Bootstrap(d.ctx, d.pool); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ {
		for i := 0; i <= MaxRows; i++ {
			col := pgx.Identifier{fmt.Sprintf("term_%d_%d", round, i)}.Sanitize()
			d.exec(t, "ALTER TABLE public.docs ADD COLUMN "+col+" tsvector")
		}
		c, _ := truthTextBrief(t, d)
		if len(c.Totals) == 0 || c.Status != Warn {
			t.Fatalf("fixture has no measured counts: %+v", c)
		}
		if d.major >= 15 && (c.Total <= MaxRows || len(c.Rows) != MaxRows ||
			c.Totals["stored"] < (round+1)*(MaxRows+1)) {
			t.Fatalf("expected clipped mixed evidence: %+v rows=%d", c.Totals, len(c.Rows))
		}
		f := finding(Report{SourceMajor: min(18, d.major),
			Target: Target{Major: 19, Method: PGUpgrade}}, c)
		if err := analyzer.UpsertFindings(d.ctx, d.pool, []analyzer.Finding{f}); err != nil {
			t.Fatal(err)
		}
		var total, sample int
		var counts map[string]int
		err := d.pool.QueryRow(d.ctx, `SELECT (detail->>'total')::int,
			jsonb_array_length(detail->'rows'), detail->'totals' FROM sage.findings
			WHERE status='open' AND category=$1 AND object_identifier=$2`,
			Category, f.ObjectIdentifier).Scan(&total, &sample, &counts)
		if err != nil || total != c.Total || sample != len(c.Rows) || !maps.Equal(counts, c.Totals) {
			t.Errorf("round %d want %v, got %v (%d, sample %d): %v",
				round, c.Totals, counts, total, sample, err)
		}
	}
}

// A missing count means that the source was not read. A measured zero is evidence.
// Concurrent upsert and dispatch are exercised in TestDeferredSourceHistory.
func TestDailyCountsSeparateMissingAndZero(t *testing.T) {
	for _, counts := range []map[string]int{nil, {}, {"stored": 0, "review": 17}} {
		c := Check{ID: "U5", Status: Unknown, Incomplete: true, Totals: counts}
		f := finding(Report{}, c)
		_, present := f.Detail["totals"]
		if len(counts) == 0 {
			if present {
				t.Error("counts should be absent when nothing could be read")
			}
			continue
		}
		saved := maps.Clone(counts)
		counts["stored"] = 21
		got, ok := f.Detail["totals"].(map[string]int)
		if !ok || !maps.Equal(saved, got) || f.Detail["incomplete"] != true {
			t.Errorf("finding lost independent counts: %#v", f.Detail)
		}
	}
}
