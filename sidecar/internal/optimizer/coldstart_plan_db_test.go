package optimizer

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/histfixture"
)

// Limiting the count bounds rows returned, but an unordered read can open
// a sequential scan even when it stops at two snapshots. Check the actual
// scan with production statistics in each history placement.
func TestColdStartUsesHistoryIndex(t *testing.T) {
	ctx := t.Context()
	p := histfixture.NewPair(t)
	for _, mode := range histfixture.Modes() {
		p.Switch(t, mode)
		s := histstore.Resolve(p.Monitored)
		_, err := s.Exec(ctx, `INSERT INTO sage.snapshots (collected_at, category, data{dbcol})
			SELECT now() - i * interval '1 second', 'system', '{}'{dbval}
			FROM generate_series(1,20000) i`)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Exec(ctx, "ANALYZE sage.snapshots"); err != nil {
			t.Fatal(err)
		}
		plan, err := testdb.Explain(ctx, s, "ANALYZE", coldStartSQL, 2)
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if !plan.Has(func(n testdb.PlanNode) bool {
			return n.Index != "" && n.ActualRows == 2 && n.ActualLoops == 1
		}) || plan.Has(func(n testdb.PlanNode) bool {
			return n.NodeType == "Seq Scan" && n.ActualLoops > 0
		}) {
			t.Errorf("%s: want two rows via the history index, got\n%s", mode, plan)
		}
	}
}
