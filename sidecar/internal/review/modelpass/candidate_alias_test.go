package modelpass

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/review/report"
)

// A model shortened a candidate hash. Never guess an ID. Allow copying the
// existing short alias of that specific candidate in the current run.
func TestReviewCandidateAliasIdentity(t *testing.T) {
	in := input(t, "db")
	in.Candidates = in.Candidates[:2]
	a := keepRanked(t, in, "t_a", "t_b")
	first, second := a.Ranking[0].CandidateID, a.Ranking[1].CandidateID
	a.Ranking[0].CandidateID, a.Ranking[1].CandidateID = "E1", "E2"
	a.Links = []linkItem{{A: "E1", B: "E2", Relation: "related", Claims: a.Ranking[0].Claims}}
	rep, err := Review(t.Context(), settings(1, "majority"), deps(always(a), nil), in)
	if err != nil || ids(rep.Ranked) != "t_a,t_b" || len(rep.Links) != 1 ||
		rep.Links[0].A != first || rep.Links[0].B != second ||
		len(rep.Rejected)+len(rep.DroppedClaims) != 0 || len(rep.Ranked[0].Claims) != 1 ||
		rep.Ranked[0].CandidateID != first || rep.Ranked[1].CandidateID != second {
		t.Fatalf("short references changed identity: %+v %v", rep, err)
	}
	if !strings.Contains((&pass{in: in}).rankTask(), "candidate alias") {
		t.Fatal("task omits the short reference contract")
	}
}

func TestReviewCandidateAliasBoundary(t *testing.T) {
	for _, invalid := range []string{"", "e1", "E01", "E1 ", "E2", "E3", "E9", "cand:debt", "deb"} {
		t.Run("invalid_"+invalid, func(t *testing.T) {
			t.Parallel()
			c := maskedReview(t)
			got := c.rankings([]rankItem{{CandidateID: invalid, Rank: 1, Decision: report.DecisionKeep}})
			if len(got) != 0 || len(c.rejected) != 1 || c.rejected[0].Reason != "unknown candidate" {
				t.Fatalf("unexpected resolution %q: %+v %+v", invalid, got, c.rejected)
			}
		})
	}
	c := maskedReview(t)
	item := rankItem{CandidateID: "E1", Rank: 1, Decision: report.DecisionNeedsEvidence,
		Claims: []agentloop.Claim{claim("Check "+maskedTable, "E1")}}
	other := rankItem{CandidateID: "debt", Rank: 1, Decision: report.DecisionKeep}
	got := c.rankings([]rankItem{item, other})
	if len(got) != 1 || got[0].CandidateID != "debt" || len(got[0].Claims) != 1 ||
		got[0].Decision != report.DecisionNeedsEvidence || len(c.rejected) != 1 ||
		c.rejected[0].Reason != "duplicate candidate" {
		t.Fatalf("mixed references must give one deferral: %+v %+v", got, c.rejected)
	}
}

func TestReviewCandidateAliasRequiresIssuedIdentity(t *testing.T) {
	c := maskedReview(t)
	valid := c.evidence["E1"]
	for _, bad := range []agentloop.Evidence{
		{}, {ID: valid.ID, Text: valid.Text, Digest: "other"},
		{ID: valid.ID, Digest: valid.Digest, Text: "{"},
		{ID: valid.ID, Digest: valid.Digest, Text: `{"candidate_id":"other"}`},
	} {
		c.evidence["E1"] = bad
		c.rejected = nil
		got := c.rankings([]rankItem{{CandidateID: "E1", Rank: 1, Decision: report.DecisionKeep}})
		if len(got) != 0 || len(c.rejected) != 1 || c.rejected[0].Reason != "unknown candidate" {
			t.Fatalf("bad alias resolved: %+v", got)
		}
	}
}
