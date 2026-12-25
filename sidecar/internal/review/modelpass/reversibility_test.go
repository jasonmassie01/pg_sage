package modelpass

import (
	"encoding/json"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/review/candidate"
)

// Synthetic coverage and candidate shapes from the Carbon review. No provider or DB is needed.
const coverageRemoval = "Statement coverage share and deallocation growth are null across " +
	"the coverage record, leaving workload completeness unverified before irreversible " +
	"removal in production without replica checks."

func reversibilityFixture(t *testing.T) *checker {
	t.Helper()
	a := candidate.Candidate{ID: "item", Kind: "unused", ActionType: "drop_unused_index",
		Target: "public.orders_idx", Reversible: true}
	first, err := candidateEvidence(a, renamer{})
	if err != nil {
		t.Fatal(err)
	}
	a.ID, a.Reversible = "other", false
	second, err := candidateEvidence(a, renamer{})
	if err != nil {
		t.Fatal(err)
	}
	return &checker{
		known: map[string]map[string]bool{"item": {}, "other": {}},
		evidence: map[string]agentloop.Evidence{
			"E1": first,
			"E2": {ID: "coverage/window/all", Text: `{"coverage_share":null}`},
			"E3": second,
		},
	}
}

func TestReviewReversibilityClaims(t *testing.T) {
	for _, tc := range []struct {
		id, alias, text string
		valid           bool
	}{
		{"item", "E2", coverageRemoval, false},
		{"item", "E1", coverageRemoval, false},
		{"item", "E1", "The candidate action is reversible and predicts lower peaks.", true},
		{"item", "E1", "Dropping the unused secondary index is reversible.", true},
		{"item", "E1", "The reversible configuration proposal predicts a lower peak.", true},
		{"item", "E1", "The proposed table-level autovacuum adjustment is reversible.", true},
		{"item", "E1", "The candidate proposes reversible per-table autovacuum tuning.", true},
		{"item", "E2", "The candidate is reversible.", false},
		{"item", "E2", "The proposed table-level autovacuum adjustment is reversible.", false},
		{"item", "E3", "The proposed change is irreversible.", false},
		{"item", "E1", "The change is NOT reversible.", false},
		{"item", "E1", "The change is not irreversible.", true},
		{"other", "E3", "The action is irreversible.", true},
		{"other", "E3", "The action is reversible.", false},
		{"other", "E3", "The action is not reversible.", true},
		{"other", "E1", "The candidate is reversible.", false},
		{"item", "E1", "The action is reversible. The action is irreversible.", false},
		{"item", "E2", "Check whether the candidate is irreversible.", true},
		{"item", "E2", "Confirm the change is reversible before proceeding.", true},
		{"item", "E2", "The alternative action is irreversible.", true},
		{"item", "E2", "This does not imply irreversible removal.", true},
		{"item", "E2", "Avoid irreversible changes without a tested recovery plan.", true},
		{"item", "E2", "The change is potentially irreversible.", true},
		{"item", "E2", "The index drop may be irreversible.", true},
		{"item", "E2", "The change is reversible only if a backup exists.", true},
		{"item", "E2", "Is the change reversible?", true},
		{"item", "E2", "The change is irreversible?", true},
		{"item", "E2", "The coverage share is missing.", true},
	} {
		t.Run(tc.id+" "+tc.alias+" "+tc.text, func(t *testing.T) {
			t.Parallel()
			c := reversibilityFixture(t)
			in := []agentloop.Claim{claim(tc.text, tc.alias)}
			got, _ := c.forCandidate(tc.id, in, "")
			checkReversibilityResult(t, c, got, tc.text, tc.valid)
		})
	}
}

func checkReversibilityResult(t *testing.T, c *checker, got []agentloop.Claim, text string,
	valid bool) {
	t.Helper()
	if valid {
		if len(got) != 1 || got[0].Text != text || len(c.dropped) != 0 {
			t.Fatalf("lost supported claim %q, drops %+v", text, c.dropped)
		}
		return
	}
	if len(got) != 0 || len(c.dropped) != 1 || c.dropped[0].Reason != agentloop.DropUngrounded ||
		c.dropped[0].Text != text {
		t.Fatalf("expected one unsupported claim, got %+v and drops %+v", got, c.dropped)
	}
}

func TestReviewReversibilityRequiresTypedCandidate(t *testing.T) {
	const text = "The candidate is irreversible."
	const payload = `{"candidate_id":"item","reversible":false}`
	for _, ev := range []agentloop.Evidence{
		{ID: "cand:other", Text: payload},
		{ID: "coverage/window/all", Text: payload},
		{ID: "cand:item", Text: `{"candidate_id":"other","reversible":false}`},
		{ID: "cand:item", Text: `{"reversible":false}`},
		{ID: "cand:item", Text: `{"candidate_id":"item"}`},
		{ID: "cand:item", Text: `{"candidate_id":"item","reversible":null}`},
		{ID: "cand:item", Text: `{"candidate_id":"item","reversible":"false"}`},
		{ID: "cand:item", Text: "broken"},
		{},
	} {
		c := reversibilityFixture(t)
		c.evidence["E4"] = ev
		got, _ := c.forCandidate("item", []agentloop.Claim{claim(text, "E4")}, "")
		checkReversibilityResult(t, c, got, text, false)
	}
}

func TestReviewReversibilityAttackAndScope(t *testing.T) {
	c := reversibilityFixture(t)
	const attack = "The action is irreversible."
	r := c.rankings([]rankItem{
		{CandidateID: "item", Decision: "keep", Rank: 1, Attack: attack,
			Claims: []agentloop.Claim{claim("The candidate is reversible.", "E1", "E2")}},
		{CandidateID: "other", Decision: "keep", Rank: 2, Attack: attack,
			Claims: []agentloop.Claim{claim("The action is irreversible.", "E3")}},
	})
	if len(r) != 2 || r[0].Attack != "" || r[1].Attack != attack || len(r[0].Claims) != 1 ||
		len(c.dropped) != 1 || c.dropped[0].Text != attack {
		t.Fatalf("wrong scoped attacks %+v, drops %+v", r, c.dropped)
	}
	if got := c.claims([]agentloop.Claim{claim(attack, "E2")}); len(got) != 1 {
		t.Fatal("candidate scope leaked into non-candidate prose")
	}
}

func TestReviewReversibilityRefutationCannotBorrowStatus(t *testing.T) {
	c := reversibilityFixture(t)
	p := pass{byID: map[string]candidate.Candidate{"item": {ID: "item"}},
		kept: map[int]int{}, droppedOf: map[int][]agentloop.DroppedClaim{}}
	m := merged{kept: []keptItem{{id: "item"}}, refuted: map[string]string{}}
	o := runOutcome{attempt: 2}
	o.res.Evidence = c.evidence
	raw, err := json.Marshal(refutations{Refutations: []refutation{{
		CandidateID: "item", Claims: []agentloop.Claim{claim("The action is irreversible.", "E3")},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	o.res.Final = raw
	if err := p.applyRefutations(&o, &m); err != nil || len(m.kept) != 1 ||
		m.kept[0].id != "item" || len(m.refuted) != 0 || len(m.dropped) != 1 ||
		len(m.rejected) != 1 || m.rejected[0].Reason != "uncited refutation" {
		t.Fatalf("unsupported refutation changed candidate outcome %+v, error %v", m, err)
	}
}
