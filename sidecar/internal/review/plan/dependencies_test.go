package plan

import (
	"context"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/review/report"
)

// Build is pure given the fixture pack and candidate list.
func TestBuildLinksRespectDirectionAndBlockUnresolvedWork(t *testing.T) {
	in := baseInput(t, "shop")
	a, b := customersIndex(), ordersIndexForLinks()
	in.Candidates = []candidate.Candidate{a, b}
	in.Report.Hypotheses = nil
	in.Report.Ranked = kept(a, b)
	dep := report.Link{A: a.ID, B: b.ID, Relation: "depends_on"}
	inverse := report.Link{A: b.ID, B: a.ID, Relation: "depends_on"}
	for _, tc := range []struct {
		name  string
		links []report.Link
		steps int
	}{
		{"duplicate dependency", []report.Link{dep, dep}, 2},
		{"cycle", []report.Link{dep, inverse}, 0},
		{"missing", []report.Link{{A: b.ID, B: "missing", Relation: "depends_on"}, dep}, 0},
		{"conflict", []report.Link{{A: a.ID, B: b.ID, Relation: "conflicts"}}, 0},
		{"supersedes", []report.Link{{A: a.ID, B: b.ID, Relation: "supersedes"}}, 0},
		{"related", []report.Link{{A: a.ID, B: b.ID, Relation: "related"}}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in.Report.Links = tc.links
			res, err := Build(context.Background(), in)
			if err != nil || len(res.Steps) != tc.steps || len(res.Advice) != 2-tc.steps {
				t.Fatalf("unexpected steps %+v advice %+v err %v", res.Steps, res.Advice, err)
			}
			if tc.steps == 0 && res.Plan != nil {
				t.Fatal("unresolved plan became executable")
			}
			if tc.name == "related" && len(res.Plan.Edges) > 0 {
				t.Fatal("related implies no ordering")
			}
			if tc.name == "duplicate dependency" {
				edges := res.Plan.Edges
				if len(edges) != 1 || edges[0] != (changeplan.Edge{From: 1, To: 2}) ||
					res.Steps[0].CandidateID != b.ID || res.Steps[1].CandidateID != a.ID {
					t.Fatalf("lost or inverted dependency: %+v %+v", edges, res.Steps)
				}
			}
		})
	}
	in.Report.Links = []report.Link{dep}
	in.Candidates[1].ActionType = candidate.ActionAdvice
	if got, err := Build(context.Background(), in); err != nil || got.Plan != nil ||
		len(got.Advice) != 2 {
		t.Fatalf("dependency on advice: %+v err=%v", got, err)
	}
}

func ordersIndexForLinks() candidate.Candidate {
	b := customersIndex()
	b.Target = "public.orders"
	b.ForwardSQL = "CREATE INDEX CONCURRENTLY sage_region ON public.orders (region)"
	b.RollbackSQL = "DROP INDEX CONCURRENTLY public.sage_region"
	b.EvidenceIDs = []string{"schema/table/public.orders", "workload/query/11"}
	b.ID = candidate.NewID(b.Generator, b.Kind, b.Target, b.ForwardSQL)
	return b
}
