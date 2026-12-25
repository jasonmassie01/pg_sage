package modelpass

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/review/candidate"
)

// Rendering is a pure projection after all parallel runs. The real model
// holdout produced a valid but empty ranking with two deterministic issues.
func TestOmittedFindingsRetainEvidenceWithoutBecomingRecommendations(t *testing.T) {
	c := candidate.Candidate{ID: "av", Kind: "vacuum_debt", Target: "public.orders",
		EvidenceIDs: []string{"table/av/public.orders"}}
	p := pass{s: Settings{Runs: 1}, in: Input{Candidates: []candidate.Candidate{c}}}
	for _, mode := range []string{"absent", "refuted", "kept"} {
		m := merged{}
		if mode == "kept" {
			m.kept = []keptItem{{id: c.ID}}
		}
		if mode == "refuted" {
			m.refuted = map[string]string{c.ID: "too few days"}
		}
		got := p.droppedCandidates(m)
		if mode == "kept" {
			if len(got) != 0 {
				t.Fatalf("kept item duplicated: %+v", got)
			}
			continue
		}
		if len(got) != 1 || got[0].CandidateID != c.ID || got[0].Kind != c.Kind ||
			got[0].Target != c.Target || len(got[0].EvidenceIDs) != 1 ||
			got[0].EvidenceIDs[0] != c.EvidenceIDs[0] || got[0].Votes != 0 {
			t.Fatalf("lost omitted signal: %+v", got)
		}
		if mode == "refuted" && got[0].Reason != "refuted: too few days" {
			t.Fatalf("missing rationale %q", got[0].Reason)
		}
		if ranked := p.ranked(m); len(ranked) != 0 {
			t.Fatalf("promoted omission: %+v", ranked)
		}
	}
}
