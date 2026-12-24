package cases

import "testing"

// Stored advice has no executor identity. Arbitrary SQL and old hints may
// not be replayed by a new version.
func TestOnlyMeasuredRoleMemoryReachesApproval(t *testing.T) {
	f := SourceFinding{ObjectIdentifier: "app", Category: "work_mem_promotion",
		RecommendedSQL: `ALTER ROLE "app" IN DATABASE "shop" SET work_mem = '40MB'`,
		RollbackSQL:    `ALTER ROLE "app" IN DATABASE "shop" RESET work_mem`,
		Detail: map[string]any{"evidence_source": "daily_role_spills", "database": "shop",
			"role_name": "app", "max_mb": float64(40)}}
	a := roleWorkMemCandidate(f)
	if a.ProposedSQL != f.RecommendedSQL || len(a.OutputModes) != 1 ||
		a.OutputModes[0] != "queue_for_approval" || len(a.VerificationPlan) == 0 {
		t.Fatalf("approval %+v", a)
	}
	for _, sql := range []string{"", f.RecommendedSQL + "; RESET ROLE",
		`ALTER ROLE "app" SET work_mem = '40MB'`,
		`ALTER ROLE "other" IN DATABASE "shop" SET work_mem = '40MB'`} {
		f.RecommendedSQL = sql
		if a := roleWorkMemCandidate(f); a.ProposedSQL != "" {
			t.Errorf("replayed %q", sql)
		}
	}
}
