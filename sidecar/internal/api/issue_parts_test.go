package api

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/cases"
)

// The category of a rule family holds a ":" of its own. Pure function: no
// concurrent access or database tests.
func TestIssuePartsKeepsTheRuleOfAFamily(t *testing.T) {
	for _, tc := range []struct {
		category, objectType, object, rule string
	}{
		{"agent_posture:AP-03", "table", "public.customers", "AP-03"},
		{"schema_lint:lint_serial_usage", "column", "public.orders/column=id",
			"lint_serial_usage"},
		{"custom:late_jobs", "database", "a:b", ""},
		{"duplicate_index", "index", "public.idx_a", ""},
		{"recoverability_unknown", "database", "restore_drill:shop", ""},
	} {
		c := cases.ProjectFinding(cases.SourceFinding{ID: "7", DatabaseName: "my:shop",
			Category: tc.category, ObjectType: tc.objectType, ObjectIdentifier: tc.object,
			RuleID: tc.rule, Title: "t", Severity: "warning"}, nil)
		category, object, _ := issueParts(c)
		if category != tc.category || object != tc.object {
			t.Errorf("%s = %q on %q, want %q", tc.category, category, object, tc.object)
		}
	}
	odd := cases.Case{ID: "finding:shop:agent_posture:AP-03", DatabaseName: "shop",
		SourceType: cases.SourceFindingType}
	if category, object, _ := issueParts(odd); category != string(cases.SourceFindingType) ||
		object != "" {
		t.Fatalf("a short id = %q on %q", category, object)
	}
}
