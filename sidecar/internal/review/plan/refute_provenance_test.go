package plan

import (
	"slices"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/report"
)

// Plan eligibility must follow structured provenance, including reports stored
// before the title label was added. A title alone cannot change the outcome.
func TestBuildRefuteKeepsHypothesesOutOfTheProposalPath(t *testing.T) {
	for _, mode := range []string{report.ConsensusRefute, report.ConsensusMajority,
		report.ConsensusSingle} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			in := baseInput(t, "shop")
			in.Report.Consensus = mode
			if mode != report.ConsensusRefute {
				in.Report.Hypotheses[0].Title = "Single-run hypothesis"
			}
			res, err := Build(t.Context(), in)
			if err != nil || res.Plan == nil || len(res.Steps) == 0 ||
				res.Steps[0].Origin != OriginGenerator {
				t.Fatalf("generator step lost: %+v %v", res, err)
			}
			if mode != report.ConsensusRefute {
				if len(res.Steps) != 2 || res.Steps[1].Origin != OriginModel ||
					!res.Steps[1].ApprovalRequired {
					t.Fatalf("missing gated proposal: %+v", res.Steps)
				}
				return
			}
			a := adviceFor(t, res, statsHyp().Target)
			if len(res.Steps) != 1 || len(res.Plan.Steps) != 1 || a.Origin != OriginModel ||
				a.Reason != ReasonAdviceOnly || !strings.Contains(a.Detail, "refuter") ||
				!slices.Equal(a.EvidenceIDs, []string{"schema/table/public.orders"}) ||
				len(in.Ladder.(*ladder).calls) != 0 {
				t.Fatalf("unchecked hypothesis escaped advisory use: %+v", res)
			}
		})
	}
}
