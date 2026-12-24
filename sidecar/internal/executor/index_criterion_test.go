package executor

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/verify"
)

func TestIndexCriterionOnlyUsesTypedEvidence(t *testing.T) {
	old := indexCriterion(analyzer.Finding{}, verify.PurposePerformance)
	if old.IndexRule || old.Purpose != verify.PurposePerformance {
		t.Fatalf("legacy: %+v", old)
	}
	fk := indexCriterion(analyzer.Finding{}, verify.PurposeForeignKey)
	if !fk.IndexRule || len(fk.IndexRoles) != 0 {
		t.Fatalf("fk: %+v", fk)
	}
	f := analyzer.Finding{Detail: map[string]any{
		"worth": map[string]any{"roles": map[string]any{
			"9223372036854775806": "beneficiary", "-1": "write"}},
	}}
	c := indexCriterion(f, verify.PurposePerformance)
	if !c.IndexRule || c.IndexRoles[9223372036854775806] != verify.RoleBeneficiary ||
		c.IndexRoles[-1] != verify.RoleWrite {
		t.Fatalf("query IDs lost: %+v", c)
	}
	f.Detail["worth"] = map[string]any{"roles": map[string]string{"1": "unexpected"}}
	if c = indexCriterion(f, verify.PurposePerformance); c.IndexRule {
		t.Fatalf("invented role: %+v", c)
	}
}
