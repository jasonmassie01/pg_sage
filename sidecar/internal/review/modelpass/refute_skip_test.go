package modelpass

import (
	"context"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/report"
)

// Under refute consensus the refuter can only refute kept candidates: when
// run 1 keeps none, a second (paid) run cannot change the answer, and its
// failure must not throw run 1's checked answer away.
func TestReview_RefuteSkipsRunTwoWhenNothingKept(t *testing.T) {
	in := input(t, "db1")
	var a answer
	for i, n := range indexNames {
		a.Ranking = append(a.Ranking, rankItem{CandidateID: dropOf(n).ID, Rank: i + 1,
			Decision: report.DecisionNeedsEvidence,
			Claims: []agentloop.Claim{claim("public."+n+" had 0 scans in the window",
				aliasOf(t, in, "index/idx/public."+n))}})
	}
	m := &scripted{reply: func(n int, _ []llm.Message) (llm.ToolResult, error) {
		if n == 0 {
			return native(a), nil
		}
		return llm.ToolResult{}, llm.ErrEmptyResponse
	}}
	store := &memStore{}
	rep, err := Review(context.Background(), settings(3, "refute"), deps(m, store), in)
	if err != nil || rep.ModelPass != report.PassDone || m.count() != 1 ||
		len(rep.Ranked) != 0 || len(rep.Dropped) != len(indexNames) || rep.RunsDone != 1 ||
		rep.Consensus != report.ConsensusRefute {
		t.Fatalf("pass %s %q after %d calls, ranked %d, dropped %d, runs %d (%v): "+
			"want done after run 1 alone", rep.ModelPass, rep.ModelPassReason, m.count(),
			len(rep.Ranked), len(rep.Dropped), rep.RunsDone, err)
	}
	if runs := store.all(); len(runs) != 1 || runs[0].Role != RoleRank {
		t.Fatalf("stored runs = %+v, want the rank run only", runs)
	}
}
