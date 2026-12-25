package modelpass

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/report"
)

// Carbon marked needs_evidence with rank zero. An abstention cannot order a
// kept recommendation, but the operator still needs its surviving citations.
func TestReviewUnrankedDeferral(t *testing.T) {
	in := input(t, "db1")
	a := keepRanked(t, in, "t_a", "t_b")
	a.Ranking[0].Decision, a.Ranking[0].Rank = report.DecisionNeedsEvidence, 0
	first := a.Ranking[0]
	a.Ranking[0].Claims = append(first.Claims, claim("public.t_a had 80 scans", "E1"))
	a.Ranking = append(a.Ranking, keepRanked(t, in, "t_a").Ranking[0])
	rep, err := Review(context.Background(), settings(1, "majority"), deps(always(a), nil), in)
	if err != nil || rep.ModelPass != report.PassDone || ids(rep.Ranked) != "t_b" ||
		!hasRejection(rep, "duplicate candidate") || hasRejection(rep, "invalid rank") {
		t.Fatalf("abstention changed rank or vote: %+v %v", rep, err)
	}
	if len(rep.Dropped) != 3 || len(rep.DroppedClaims) != 1 {
		t.Fatalf("wrong withholding or claim count: %+v", rep)
	}
	assertDeferral(t, rep.Dropped[0], first.CandidateID)
}

func assertDeferral(t *testing.T, d report.Dropped, id string) {
	t.Helper()
	var fields struct {
		Claims []agentloop.Claim
	}
	data, err := json.Marshal(d)
	if err != nil || json.Unmarshal(data, &fields) != nil ||
		d.CandidateID != id || d.Votes != 0 || !strings.Contains(d.Reason, "more evidence") ||
		len(fields.Claims) != 1 || fields.Claims[0].Text != "public.t_a had 0 scans in the window" ||
		strings.Join(fields.Claims[0].EvidenceIDs, ",") != "index/idx/public.t_a" {
		t.Fatalf("operator lost deferral context: %s %v", data, err)
	}
}

func TestReviewRankDecisionBoundary(t *testing.T) {
	for _, tc := range []struct {
		decision string
		rank     int
		accept   bool
	}{
		{"keep", 0, false}, {"drop", 0, false}, {"needs_evidence", -1, false},
		{"needs_evidence", 0, true}, {"needs_evidence", 1, true},
		{"", 0, false}, {"keep", 1, true}, {"drop", 1, true},
	} {
		t.Run(tc.decision, func(t *testing.T) {
			t.Parallel()
			c := maskedReview(t)
			item := rankItem{CandidateID: "debt", Rank: tc.rank, Decision: tc.decision,
				Claims: []agentloop.Claim{claim("Check worker availability.", "E1")}}
			got := c.rankings([]rankItem{item})
			if tc.accept && (len(got) != 1 || got[0].Decision != tc.decision ||
				got[0].Rank != tc.rank || len(got[0].Claims) != 1 || len(c.rejected) != 0) {
				t.Fatalf("lost checked ranking: %+v %+v", got, c.rejected)
			}
			if !tc.accept && (len(got) != 0 || len(c.rejected) != 1 || c.kept != 0) {
				t.Fatalf("accepted invalid entry: %+v %+v", got, c.rejected)
			}
		})
	}
}

func TestReviewDeferralDoesNotOverrideMajority(t *testing.T) {
	in := input(t, "db1")
	m := &scripted{reply: func(n int, _ []llm.Message) (llm.ToolResult, error) {
		a := keepRanked(t, in, "t_a")
		if n%3 == 0 {
			a.Ranking[0].Decision, a.Ranking[0].Rank = report.DecisionNeedsEvidence, 0
		}
		return native(a), nil
	}}
	rep, err := Review(context.Background(), settings(3, "majority"), deps(m, nil), in)
	if err != nil || ids(rep.Ranked) != "t_a" || rep.Ranked[0].Votes != 2 ||
		rep.Ranked[0].Rank != 1 || len(rep.Rejected) != 0 {
		t.Fatalf("expected two keeps and one abstention: %+v %v", rep, err)
	}
	for _, d := range rep.Dropped {
		if strings.Contains(d.Reason, "more evidence") {
			t.Fatalf("another candidate inherited the abstention: %+v", d)
		}
	}
}

func TestReviewRankPromptAndSchema(t *testing.T) {
	cfg := (&pass{}).rankConfig()
	if !strings.Contains(cfg.Task, "including drop and needs_evidence") ||
		!strings.Contains(cfg.Task, "starting at 1") ||
		!strings.Contains(cfg.Task, "reversible") ||
		!json.Valid(cfg.Final.Parameters) ||
		!strings.Contains(string(cfg.Final.Parameters), `"rank":{"type":"integer","minimum":1}`) {
		t.Fatal("ranking task must specify a positive rank and preserve reversibility")
	}
}
