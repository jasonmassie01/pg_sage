package upgradecheck

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// Pure planning. Claim concurrency and PostgreSQL readback belong in the DB fixtures.
func TestPostUpgradeRefreshPhase(t *testing.T) {
	for _, major := range []int{17, 18} {
		in := baseInput()
		in.Change.New = major * 10000
		in.Tables = nil
		in.Reindex = nil
		for i := range 124 {
			table := LiveTable{Name: fmt.Sprintf("public.t_%03d", i), OID: uint32(i + 1),
				DatabaseOID: 11, Node: uint32(100 + i), CanMaintain: true, Bytes: int64(i),
				NeedsRefresh: true}
			if i >= 121 {
				table.Parent, table.Node = true, 0
			}
			in.Tables = append(in.Tables, table)
		}
		d := buildPostUpgrade(in)
		p := withFindings(d.Plan)
		if len(p.Steps) != 124 || p.RefreshCount() != 124 {
			t.Fatalf("PG%d lost refresh targets (%d): %v", major, len(p.Steps), d.Operator)
		}
		assertValid(t, p)
		h := changeplan.PlanHash(p)
		for i, s := range p.Steps {
			wantOnly := i >= 121 && major == 18
			if strings.HasPrefix(s.ProposedSQL, "ANALYZE ONLY ") != wantOnly ||
				strings.Contains(s.ProposedSQL, ",") || s.Ordinal != i+1 ||
				p.Scope.UpgradeTargets[i].Parent != (i >= 121) {
				t.Fatalf("unexpected item %d: %+v", i, s)
			}
		}
		p.Scope.UpgradeTargets[98].Relation++
		if changeplan.PlanHash(p) == h {
			t.Fatal("changing an item retained approval")
		}
	}
}
