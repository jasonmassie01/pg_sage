package cases

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/signalid"
)

// Projections are stateless. Real statements run in producercontract on isolated relations.
func TestVacuumCannotResurrectWithheldWork(t *testing.T) {
	t.Parallel()
	f := SourceFinding{Category: "table_bloat", ObjectType: "table",
		ObjectIdentifier: "public.orders", Title: "Dead rows"}
	for _, d := range []map[string]any{
		{"io_saturated": true}, {"deferred_reason": "busy"},
	} {
		f.Detail = d
		got := ProjectFinding(f, testClassify)
		if len(got.ActionCandidates) != 0 {
			t.Errorf("offered deferred work: %+v", got.ActionCandidates)
		}
	}
}
func TestVacuumRequiresOneQualifiedRelation(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "orders", "a.b.c", "a.", ".b", "a.b;", "a.b\x00other",
		"a.b\n", "a." + string(make([]byte, 64))} {
		f := SourceFinding{Category: "table_bloat", ObjectType: "table", ObjectIdentifier: name}
		c := ProjectFinding(f, testClassify)
		if len(c.ActionCandidates) != 0 {
			t.Errorf("unbound finding for %q: %+v", name, c)
		}
		i := rcaShapedIncident(signalid.VacuumBlocked,
			"Autovacuum falling behind -- dead tuple accumulation", name)
		for _, a := range ProjectIncident(i).ActionCandidates {
			if a.ActionType == "vacuum_table" {
				t.Errorf("incident offered %q", a.ProposedSQL)
			}
		}
	}
}
