package modelpass

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/sre"
)

const (
	maskedTable = "t_7e3addedb8.t_d34c8c712d"
	tableFact   = "table/av/" + maskedTable
	maskedIndex = "t_7e3addedb8.t_abcdef4321"
	indexFact   = "index/idx/" + maskedIndex
)

func maskedReview(t *testing.T) *checker {
	t.Helper()
	ev, err := candidateEvidence(candidate.Candidate{
		ID: "debt", Target: maskedTable, Kind: "table_autovacuum",
		EvidenceIDs: []string{tableFact},
	}, renamer{})
	if err != nil {
		t.Fatalf("seed synthetic candidate: %v", err)
	}
	return &checker{
		known: map[string]map[string]bool{
			"debt": {tableFact: true}, "other": {indexFact: true},
		},
		evidence: map[string]agentloop.Evidence{
			"E1": ev,
			"E2": {ID: tableFact, Text: tableFact + ` {"id":"` + tableFact +
				`","table":"` + maskedTable + `","live_tuples":42}`, Values: []string{"42"}},
			"E3": {ID: indexFact, Text: indexFact + ` {"id":"` + indexFact +
				`","schema":"t_7e3addedb8","index":"t_abcdef4321","scans":2}`,
				Values: []string{"2"}},
		},
	}
}

// Same shape as a live masked autovacuum submission. A lost observation cascades into
// the attack, report and hypothesis because they can only cite surviving evidence.
func TestReviewRetainsMaskedHandoff(t *testing.T) {
	c := maskedReview(t)
	text := "Dead tuples accumulated on " + maskedTable + "."
	claims := []agentloop.Claim{claim(text, "E1")}
	why := "Check worker capacity on " + maskedTable + " before applying."
	r := c.rankings([]rankItem{{CandidateID: "debt", Rank: 1, Decision: "keep",
		Claims: claims, Attack: why}})
	if len(r) != 1 || r[0].Attack != why || len(r[0].Claims) != 1 ||
		r[0].Claims[0].Text != text || strings.Join(r[0].Claims[0].EvidenceIDs, ",") != "cand:debt" {
		t.Fatalf("lost ranked evidence: %+v, drops %+v", r, c.dropped)
	}
	title := "Check autoanalyze on " + maskedTable
	h := c.hypotheses([]hypothesis{{Title: title, Target: maskedTable,
		Kind: "vacuum", Rationale: why, Claims: claims}})
	s := c.reports([]reportItem{{Dimension: "configuration", Text: why, Claims: claims}})
	if len(h) != 1 || h[0].Target != maskedTable || h[0].Title != title || h[0].Rationale != why ||
		len(s) != 1 || s[0].Text != why || c.kept != 3 || len(c.rejected)+len(c.dropped) != 0 {
		t.Fatalf("handoff %+v %+v, dropped %+v rejected %+v", h, s, c.dropped, c.rejected)
	}
}

func TestReviewMaskedIdentifierBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, text, alias string
		valid             bool
	}{
		{"candidate", maskedTable, "E1", true},
		{"table", "Review (" + maskedTable + ").", "E2", true},
		{"index", maskedIndex + " needs a replica check.", "E3", true},
		{"observation", maskedIndex + " had 2 scans", "E3", true},
		{"wrong metric", maskedIndex + " had 2 bytes", "E3", false},
		{"borrowed value", maskedTable + " had 42 scans", "E2", false},
		{"duration", maskedTable + " was slow for 42 ms", "E2", false},
		{"unicode", maskedTable + " had ４２ scans", "E2", false},
		{"two objects", maskedTable + " and " + maskedIndex, "E1", false},
		{"uncited", maskedTable, "", false},
		{"prefix", "ß" + maskedTable, "E1", false},
		{"joined", maskedTable + "x", "E1", false},
		{"wrong schema", "abc." + maskedTable, "E1", false},
		{"long path", maskedTable + ".part", "E2", false},
		{"alias", maskedTable + " (E1)", "E1", false},
		{"foreign", maskedTable, "E3", false},
		{"absent", "t_0000000001.t_0000000002", "E1", false},
		{"empty", "", "E1", false},
		{"oversized", maskedTable + strings.Repeat("!", sre.MaxClaimRunes), "E1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := maskedReview(t)
			var cited []agentloop.Evidence
			if tc.alias != "" {
				cited = append(cited, c.evidence[tc.alias])
			}
			if err := c.ground(tc.text, cited); (err == nil) != tc.valid {
				t.Errorf("valid=%v, got %v", tc.valid, err)
			}
		})
	}
}

func TestReviewMaskedScopeAndMalformedEvidence(t *testing.T) {
	c := maskedReview(t)
	in := []agentloop.Claim{claim("Check "+maskedTable, "E1"), claim(maskedTable, "E2")}
	if out, why := c.forCandidate("other", in, maskedTable); len(out) != 0 || why != "" ||
		len(c.dropped) != 3 || c.dropped[0].Reason != agentloop.DropUngrounded {
		t.Fatalf("borrowed target or wrong diagnostic: %+v %q %+v", out, why, c.dropped)
	}
	if out, why := c.forCandidate("debt", in, maskedTable); len(out) != 2 || why != maskedTable {
		t.Fatalf("scope lingered after rejection: %+v %q", out, why)
	}
	for _, bad := range []agentloop.Evidence{
		{ID: "cand:other", Text: c.evidence["E1"].Text},
		{ID: "cand:debt", Text: "broken", Values: []string{maskedTable}},
		{ID: tableFact, Text: tableFact + ` {"id":"wrong","table":"` + maskedTable + `"}`},
		{ID: tableFact, Text: tableFact + ` {"id":"` + tableFact + `","table":"other"}`},
		{ID: "history", Text: maskedTable, Values: []string{maskedTable}},
	} {
		if c.ground(maskedTable, []agentloop.Evidence{bad}) == nil {
			t.Errorf("accepted malformed identity for %q", bad.ID)
		}
	}
}
