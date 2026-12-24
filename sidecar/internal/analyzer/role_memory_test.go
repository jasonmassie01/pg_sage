package analyzer

import (
	"github.com/pg-sage/sidecar/internal/rolework"
	"testing"
)

func TestRoleMemoryWithoutPrivilegesAdvisesOnly(t *testing.T) {
	p := rolework.Proposal{Sample: rolework.Sample{Database: "shop", Role: "reporting"}, MB: 40}
	f := MeasuredRoleMemory(p)
	showRoleMemorySteps(&f)
	if f.RecommendedSQL != "" || f.RollbackSQL != "" || f.Detail["manual_sql"] != p.Statement() ||
		f.Detail["manual_undo"] != p.Undo() {
		t.Fatalf("wrong manual plan %+v", f)
	}
}
