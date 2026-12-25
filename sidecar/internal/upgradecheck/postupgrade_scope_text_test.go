package upgradecheck

import (
	"strings"
	"testing"
)

// This is the text people approve. The same event can have only indexing,
// only statistics, both, or no executable work. Pure projection, no shared state.
func TestPostUpgradeBuild_AuthorityInGoal(t *testing.T) {
	for _, tc := range []struct {
		label   string
		major   int
		indexes bool
		want    string
	}{
		{"both", 17, true, "PostgreSQL 17. Refresh statistics on 5 tables, then rebuild 1 index."},
		{"analyze", 17, false, "PostgreSQL 17. Refresh statistics on 5 tables."},
		{"index", 18, true, "PostgreSQL 18. Rebuild 1 index."},
		{"manual", 18, false, "PostgreSQL 18. No automatic steps."},
	} {
		t.Run(tc.label, func(t *testing.T) {
			in := baseInput()
			in.Change.New = tc.major*10000 + 2
			if !tc.indexes {
				in.Reindex = nil
			}
			d := buildPostUpgrade(in)
			if d.Plan.Goal != tc.want {
				t.Fatalf("approval scope %q, want %q", d.Plan.Goal, tc.want)
			}
			if tc.major == 18 && (len(d.Skipped) != 1 ||
				!strings.Contains(d.Skipped[0], "extension statistics")) {
				t.Fatalf("explain the remaining work: %q", d.Skipped)
			}
		})
	}
}

func TestPostUpgradeBuild_OperatorNamesBoundedAndQuoted(t *testing.T) {
	in := baseInput()
	in.Tables[2].Name = "odd\nname"
	for i := range in.Tables {
		in.Tables[i].CanMaintain = false
	}
	advice := strings.Join(buildPostUpgrade(in).Operator, " ")
	if !strings.Contains(advice, "and 2 more") || !strings.Contains(advice, `"odd\nname"`) ||
		strings.Contains(advice, "public.small") || strings.Contains(advice, "odd\nname") {
		t.Fatalf("unbounded or ambiguous list %q", advice)
	}
}
