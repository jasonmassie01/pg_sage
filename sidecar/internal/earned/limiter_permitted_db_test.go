package earned

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/policy"
)

// A person who lets pg_sage act alone decides for the classes the ledger has
// no record of. A record, a cap or a safety signal still wins.

func analyzeOrders() policy.ActionRequest {
	return policy.ActionRequest{Feature: "analyze", SQL: "ANALYZE public.orders",
		TargetObjs: []string{"public.orders"},
		Contract: &policy.ActionContract{ActionType: "analyze_table",
			RiskTier: policy.RiskSafe, RollbackClass: policy.RollbackNoRollbackNeeded}}
}

func (lf *limiterFixture) permitted(req policy.ActionRequest) policy.AutonomyLimit {
	lf.t.Helper()
	got, err := lf.lim.PermittedLimit(lf.ctx, req)
	if err != nil {
		lf.t.Fatalf("PermittedLimit: %v", err)
	}
	return got
}

func TestPermissionStandsInForAnUnsetLevelOnly(t *testing.T) {
	lf := newLimiterFixture(t)
	req := analyzeOrders()
	if got := lf.permitted(req); got.Level != 3 || got.Granted != 1 || got.Downgraded ||
		got.Class != string(ClassAnalyze) || got.Family != string(FamilyHygiene) {
		t.Fatalf("unset class with a permission = %+v, want L3 on a granted L1", got)
	}
	if got := lf.limit(req); got.Level != 1 {
		t.Fatalf("the ledger's own answer = %+v, want L1", got)
	}
	if st, err := lf.svc.Granted(lf.ctx, FamilyHygiene, ClassAnalyze); err != nil || st.Stored {
		t.Fatalf("the read stored a level: %+v %v", st, err)
	}
	for _, level := range []Level{L1, L2} {
		f := newLimiterFixture(t)
		f.seedLevel(FamilyHygiene, ClassAnalyze, level)
		if got := f.permitted(req); got.Level != int(level) {
			t.Errorf("recorded L%d with a permission = %+v, want the record", level, got)
		}
	}
}

func TestPermissionKeepsSignalsAndCaps(t *testing.T) {
	lf := newLimiterFixture(t)
	lf.ha.state = HAState{Role: RoleReplica}
	if got := lf.permitted(analyzeOrders()); got.Level > 1 || !got.Downgraded ||
		len(got.Reasons) == 0 {
		t.Fatalf("a safety signal was lifted: %+v", got)
	}

	lf = newLimiterFixture(t)
	purge := analyzeOrders()
	purge.Contract = &policy.ActionContract{ActionType: "retention_delete",
		RiskTier: policy.RiskHigh, RollbackClass: policy.RollbackForwardFixOnly}
	if got := lf.permitted(purge); got.Level > 1 {
		t.Fatalf("an irreversible class was permitted alone: %+v", got)
	}
	freeze := freezeRequest(lf.clock.Now())
	if got, own := lf.permitted(freeze), lf.limit(freeze); got.Level != own.Level {
		t.Fatalf("an incident class was permitted alone: %+v, ledger %+v", got, own)
	}
}
