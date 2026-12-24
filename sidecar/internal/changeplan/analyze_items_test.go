package changeplan

import (
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
)

// Pure selection. Serial claims and recovery are exercised by upgradecheck.
func TestRefreshPhaseKeepsUnauthorizedPlansBounded(t *testing.T) {
	p := Plan{Origin: OriginGenerator, CreatedBy: "pg_sage post_upgrade",
		OriginRef: "post_upgrade:app:17"}
	for i := range 120 {
		p.Steps = append(p.Steps, Step{Ordinal: i + 1, Kind: KindAction,
			ActionType: "analyze_table", ProposedSQL: "ANALYZE public.t"})
		p.Scope.UpgradeTargets = append(p.Scope.UpgradeTargets, executor.UpgradeTarget{
			Database: 7, Relation: uint32(i + 20), Node: uint32(i + 70)})
	}
	if p.stepLimit() != 169 || p.checkRefreshStatements() != nil {
		t.Fatalf("unavailable phase: %d", p.stepLimit())
	}
	p.Steps[5].ProposedSQL = "ANALYZE public.one, public.two"
	if !errors.Is(p.checkRefreshStatements(), errLegacyRefresh) {
		t.Fatal("accepted an unbound list")
	}
	p.Origin = OriginPerson
	if p.stepLimit() != MaxSteps || p.RefreshCount() != 0 {
		t.Fatal("untrusted plan expanded scope")
	}
	p.Origin = OriginGenerator
	p.Scope.UpgradeTargets = nil
	if p.stepLimit() != MaxSteps {
		t.Fatal("unbound steps expanded scope")
	}
}
