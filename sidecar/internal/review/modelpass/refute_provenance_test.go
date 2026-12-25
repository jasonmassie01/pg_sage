package modelpass

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/report"
)

func advisoryAnswer(t *testing.T, in Input) answer {
	t.Helper()
	a := keepRanked(t, in, "t_a", "t_b")
	fact := aliasOf(t, in, "index/idx/public.t_a")
	claims := []agentloop.Claim{claim("public.t_a had 0 scans", fact)}
	a.Links = []linkItem{{A: dropOf("t_a").ID, B: dropOf("t_b").ID,
		Relation: "related", Claims: claims}}
	a.Hypotheses = []hypothesis{{Title: "Investigate usage", Kind: "stats",
		Target: "public.t", Claims: claims}}
	return a
}

// The second response can contest candidates only. A skipped second response
// must leave the same restrictions in place when the first kept no candidates.
func TestRefuteRetainsOnlyLabeledSingleRunAdvice(t *testing.T) {
	for _, keep := range []bool{true, false} {
		in := input(t, "db1")
		a := advisoryAnswer(t, in)
		wantCalls := 2
		if !keep {
			wantCalls = 1
			for i := range a.Ranking {
				a.Ranking[i].Decision = report.DecisionNeedsEvidence
			}
		}
		m := &scripted{reply: func(n int, _ []llm.Message) (llm.ToolResult, error) {
			if n == 0 {
				return native(a), nil
			}
			res := native(refutations{Refutations: []refutation{}})
			res.ToolCalls[0].Name = refuteName
			return res, nil
		}}
		rep, err := Review(t.Context(), settings(3, "refute"), deps(m, nil), in)
		if err != nil || rep.ModelPass != report.PassDone || rep.Consensus != report.ConsensusRefute ||
			len(rep.Hypotheses) != 1 || len(rep.Links) != 0 || m.count() != wantCalls {
			t.Fatalf("refute keep=%v: %+v %v calls=%d", keep, rep, err, m.count())
		}
		h := rep.Hypotheses[0]
		if !strings.Contains(h.Title, "Single-run") || !strings.Contains(h.Title, "Investigate usage") ||
			h.Votes != 1 || len(h.Claims) != 1 || h.Claims[0].Text != "public.t_a had 0 scans" ||
			!hasRejection(rep, "link unchecked by refuter") {
			t.Fatalf("unexpected provenance: %+v rejections=%+v", h, rep.Rejected)
		}
	}
}

func TestMajorityAndSingleKeepCheckedLinksAndOriginalTitles(t *testing.T) {
	for _, s := range []Settings{settings(1, "refute"), settings(3, "majority")} {
		t.Run(s.Consensus, func(t *testing.T) {
			t.Parallel()
			in := input(t, "db1")
			rep, err := Review(t.Context(), s, deps(always(advisoryAnswer(t, in)), nil), in)
			if err != nil || len(rep.Hypotheses) != 1 || rep.Hypotheses[0].Title != "Investigate usage" ||
				rep.Hypotheses[0].Votes != s.Runs || len(rep.Links) != 1 ||
				rep.Links[0].Votes != s.Runs || rep.Links[0].Relation != "related" {
				t.Fatalf("unaffected consensus %s: %+v %v", s.Consensus, rep, err)
			}
		})
	}
}
