package plan

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/review/gen/autovacuum"
)

// Exercise the real generator. A table snapshot is evidence of debt, but it
// does not bind a statement or establish that a maintenance change succeeded.
func TestAutovacuumAdviceExplainsMissingMeasurement(t *testing.T) {
	t.Parallel()
	in := baseInput(t, "shop")
	spec := fixtureSpec("shop")
	fact := workpack.AutovacuumFact{ID: "table/av/public.orders", Table: "public.orders",
		LiveTuples: int64(10000000), Reloptions: map[string]string{}, ReloptionsText: []string{}}
	av := &workpack.Autovacuum{Total: 1}
	for i, n := range []int64{120000, 390000, 930000, 1550000} {
		fact.DeadTuples = append(fact.DeadTuples, &n)
		av.Days = append(av.Days, spec.Window.To.AddDate(0, 0, i-4).Format("2006-01-02"))
	}
	av.Tables = []workpack.AutovacuumFact{fact}
	spec.Autovacuum = av
	in.Pack = mustPack(t, spec)
	cs, _, err := autovacuum.New().Generate(context.Background(), in.Pack,
		candidate.Env{Database: "shop", WindowDays: 30})
	if err != nil || len(cs) != 1 || cs[0].ActionType != "set_table_autovacuum" {
		t.Fatalf("autovacuum candidate %+v: %v", cs, err)
	}
	in.Candidates, in.Report.Ranked, in.Report.Hypotheses = cs, kept(cs...), nil
	result, err := Build(context.Background(), in)
	if err != nil || result.Plan != nil || len(result.Advice) != 1 {
		t.Fatalf("expected advisory only: %+v, %v", result, err)
	}
	a := result.Advice[0]
	if a.Reason != ReasonNotMeasurable || !slices.Equal(a.EvidenceIDs, cs[0].EvidenceIDs) ||
		!strings.Contains(a.Detail, "public.orders") || !strings.Contains(a.Detail, "dead tuples") ||
		strings.Contains(a.Detail, "columns") {
		t.Fatalf("missing specific measurement guidance: %+v", a)
	}
}

func TestMeasurementAdviceDistinguishesUnresolvedFromUnobserved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		evidence []string
		want     string
	}{
		{"unresolved", []string{"index/idx/public.unknown"}, "measurable workload"},
		{"absent", nil, "measurable workload"},
		{"unobserved", []string{"schema/table/public.orders"}, "public.orders"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput(t, "shop")
			spec := fixtureSpec("shop")
			spec.Texts = nil
			in.Pack = mustPack(t, spec)
			c := statusIndex()
			c.EvidenceIDs = tc.evidence
			in.Candidates, in.Report.Ranked, in.Report.Hypotheses = []candidate.Candidate{c}, kept(c), nil
			res, err := Build(context.Background(), in)
			if err != nil || res.Plan != nil || len(res.Advice) != 1 {
				t.Fatalf("expected one refusal: %+v, %v", res, err)
			}
			a := res.Advice[0]
			if a.Reason != ReasonNotMeasurable || !strings.Contains(a.Detail, tc.want) ||
				strings.Contains(a.Detail, "  ") {
				t.Fatalf("misleading measurement explanation: %+v", a)
			}
		})
	}
}
