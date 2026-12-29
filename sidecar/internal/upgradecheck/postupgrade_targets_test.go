package upgradecheck

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// The draft has no shared state. Concurrent producers and database failures
// run through the actual PostgreSQL store in postupgrade_db_test.go.
func checkStatistics(t *testing.T, d postUpgradeDraft, names []string, indexes int) {
	t.Helper()
	p := d.Plan
	total := len(names) + indexes
	if len(p.Steps) != total || len(d.Findings) != total || len(p.Scope.Objects) != total {
		t.Fatalf("want %d separate steps, scope entries and findings: %+v", total, d)
	}
	var edges []changeplan.Edge
	seen := map[string]bool{}
	for i, s := range p.Steps {
		f := d.Findings[i]
		if s.Ordinal != i+1 || f.Ident == "" || f.Title == "" || f.SQL != s.ProposedSQL ||
			seen[f.Ident] {
			t.Fatalf("duplicate or unbound step %d: %+v %+v", i+1, s, f)
		}
		seen[f.Ident] = true
		if i < len(names) {
			checkAnalyzeStep(t, s, f, "public."+names[i], p.Scope.Objects[i])
		} else if s.ActionType != ReindexAction {
			t.Fatalf("unexpected post-statistics action %q", s.ActionType)
		}
		if i > 0 && len(names) > 0 {
			edges = append(edges, changeplan.Edge{From: min(i, len(names)), To: i + 1})
		}
	}
	if !slices.Equal(p.Edges, edges) {
		t.Fatalf("dependencies %v, want %v", p.Edges, edges)
	}
	if total > 0 {
		assertValid(t, withFindings(p))
	}
}

func checkAnalyzeStep(t *testing.T, s changeplan.Step, f postUpgradeFinding, name, obj string) {
	t.Helper()
	id, ok := f.Detail["analyze_relid"].(uint32)
	if !ok || id == 0 || f.ObjectType != "table" || obj != name || !strings.Contains(f.Title, name) {
		t.Fatalf("unbound table %q: %+v", name, f)
	}
	if s.Kind != changeplan.KindAction || s.ActionType != "analyze_table" ||
		s.ProposedSQL != "ANALYZE "+name || s.RollbackSQL != "" ||
		s.Metric != changeplan.MetricTimePerCall || s.ExpectedSource != changeplan.SourceNone ||
		s.OnInconclusive != changeplan.ActionKeep || s.OnRegressed != changeplan.ActionHaltAsk ||
		s.OnUnverifiable != changeplan.ActionHaltAsk || s.DeadlineMinutes != 6*60 {
		t.Fatalf("bad statistics contract for %q: %+v", name, s)
	}
}

func TestPostUpgradeBuild_TargetSafetyAndNoInventedQueries(t *testing.T) {
	in := baseInput()
	in.Tables = append(in.Tables, in.Tables[1])
	in.Fallback = nil
	d := buildPostUpgrade(in)
	checkStatistics(t, d, []string{"notes", "orders"}, 1)
	if !strings.Contains(strings.Join(d.Operator, " "), "3 tables") ||
		!slices.Equal(d.Plan.Scope.QueryIDs, []int64{11, 12, 13}) {
		t.Fatalf("missing queries did not leave the right work for the operator: %+v", d)
	}
	in.Brief = nil
	in.Tables = in.Tables[:1]
	in.Fallback = []int64{9, 9, 7}
	in.Tables[0].Name = `public."a,b"`
	d = buildPostUpgrade(in)
	checkStatistics(t, d, []string{`"a,b"`}, 0)
	if !slices.Equal(d.Plan.Steps[0].TargetQueryIDs, []int64{9, 7}) {
		t.Fatalf("duplicate targets %v", d.Plan.Steps[0].TargetQueryIDs)
	}
}

func TestPostUpgradeBuild_RejectsUnboundSnapshots(t *testing.T) {
	for _, mutate := range []func(*LiveTable){
		func(t *LiveTable) { t.OID = 0 },
		func(t *LiveTable) { t.Node = 0 },
		func(t *LiveTable) { t.DatabaseOID = 0 },
		func(t *LiveTable) { t.Name = "" },
		func(t *LiveTable) { t.Name = "public." + strings.Repeat("x", 201) },
		func(t *LiveTable) { t.Bytes = -1 },
		func(t *LiveTable) { t.Unsupported = true },
	} {
		in := baseInput()
		in.Brief = nil
		in.Tables = in.Tables[:1]
		mutate(&in.Tables[0])
		d := buildPostUpgrade(in)
		if len(d.Plan.Steps) != 0 || len(d.Findings) != 0 || len(d.Operator) == 0 {
			t.Fatalf("unbound target hidden or runnable: %+v", d)
		}
	}
}

func TestPostUpgradeBuild_ExactPlanLimit(t *testing.T) {
	for _, n := range []int{1, 49, 50, 51} {
		in := baseInput()
		in.Brief = nil
		in.Tables = nil
		var want []string
		for i := range n {
			name := fmt.Sprintf("t%02d", i)
			in.Tables = append(in.Tables, LiveTable{OID: uint32(i + 1), Name: "public." + name,
				DatabaseOID: 17, Node: uint32(i + 1), CanMaintain: true, Bytes: 8})
			want = append(want, name)
		}
		d := buildPostUpgrade(in)
		checkStatistics(t, d, want, 0)
		// The unrelated live index has no saved brief. It must be the only
		// manual work, even when the statistics phase passes 50 tables.
		if len(d.Operator) != 1 || !strings.Contains(d.Operator[0], "public.notes_a") ||
			strings.Contains(d.Operator[0], "REINDEX") || d.Plan.RefreshCount() != n {
			t.Fatalf("unexpected operator scope for %d tables: %v", n, d.Operator)
		}
	}
}

// The plan still caps ordinary steps at 50. The generated refresh phase
// has a separate limit on individually approved table identities.
func TestPostUpgradeBuild_RefreshItemLimit(t *testing.T) {
	in := baseInput()
	in.Brief, in.Tables, in.Reindex = nil, nil, nil
	for i := range 10001 {
		in.Tables = append(in.Tables, LiveTable{OID: uint32(i + 1), DatabaseOID: 17,
			Name: fmt.Sprintf("public.item_%05d", i), Node: uint32(i + 1), CanMaintain: true})
	}
	for _, n := range []int{10000, 10001} {
		copy := in
		copy.Tables = in.Tables[:n]
		d := buildPostUpgrade(copy)
		p := d.Plan
		if p.RefreshCount() != 10000 || len(d.Findings) != 10000 || len(p.Scope.UpgradeTargets) != 10000 ||
			p.Scope.UpgradeTargets[9999].Relation != 10000 || p.Steps[9999].Ordinal != 10000 ||
			p.Steps[9999].ProposedSQL != "ANALYZE public.item_09999" {
			t.Fatalf("lost or expanded %d-table scope, retained %d", n, len(p.Steps))
		}
		if (len(d.Operator) > 0) != (n > 10000) ||
			(n > 10000 && !strings.Contains(d.Operator[0], "10000")) {
			t.Fatalf("overflow guidance at %d: %v", n, d.Operator)
		}
	}
}
