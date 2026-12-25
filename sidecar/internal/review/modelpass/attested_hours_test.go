package modelpass

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// The coverage pack stores integer hours, a nullable share and separate
// missing-hour counters. The live coverage reader has a different window.
const (
	hourFactID  = "coverage/window/all"
	hourPayload = `{"id":"coverage/window/all","hours":0,"covered_exec_share":null,` +
		`"hours_missing":0,"dealloc_growth":null}`
	hourAttack = "Local counters do not capture replica scans, statement coverage hours " +
		"and share are null while an active query accesses the parent table."
	hourWorkload = "A query touching the parent table executed during the survey, while " +
		"overall statement coverage share and covered hours are null and lack a comparable " +
		"prior window."
)

func hourFact(n string) agentloop.Evidence {
	body := strings.Replace(hourPayload, `"hours":0`, `"hours":`+n, 1)
	return agentloop.Evidence{ID: hourFactID, Text: hourFactID + " " + body}
}

func TestReviewCoverageHours(t *testing.T) {
	for _, tc := range []struct {
		text, n string
		valid   bool
	}{
		{hourAttack, "0", false},
		{hourWorkload, "0", false},
		{"Covered hours are null.", "1", false},
		{"STATEMENT COVERAGE HOURS ARE NULL.", "0", false},
		{"Statement coverage share and hours were both null.", "0", false},
		{"Coverage hours and execution share are both null.", "0", false},
		{"The sample has null covered hours.", "0", false},
		{"Covered hours are zero.", "1", false},
		{"Statement share is null with zero covered hours.", "1", false},
		{"There were no covered hours.", "1", false},
		{"Coverage hours are not null.", "0", true},
		{"Statement coverage share is null with zero covered hours.", "0", true},
		{"Statement coverage share and deallocation growth are null.", "0", true},
		{"Statement coverage hours are zero and share is null.", "0", true},
		{"Coverage hours are zero, not null.", "0", true},
		{"There were no covered hours.", "0", true},
		{"Coverage hours are zero but execution share is null.", "0", true},
		{"Null statement coverage share limits attribution.", "0", true},
		{"There are zero observed hours in review_coverage.", "1", true},
		{"Are coverage hours null?", "1", true},
		{"Verify whether coverage hours and share are null.", "1", true},
		{"If covered hours are null, check the source.", "0", true},
		{"Check whether coverage hours are zero.", "1", true},
		{"Statement coverage share is null and observed hours are missing.", "1", true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			got := (&checker{}).ground(tc.text, []agentloop.Evidence{hourFact(tc.n)})
			if (got == nil) != tc.valid {
				t.Errorf("hours %s want valid=%t got %v", tc.n, tc.valid, got)
			}
		})
	}
}

func TestReviewCoverageHourSources(t *testing.T) {
	const zero = "Coverage hours are zero."
	good := hourFact("0")
	wrong := agentloop.Evidence{ID: "review/3/1/history_1", Text: coverageSample}
	wrongObject := good
	wrongObject.Text = strings.Replace(good.Text, `"id":"coverage/window/all"`, `"id":"other"`, 1)
	missing := good
	missing.Text = strings.Replace(good.Text, `"hours":0,`, "", 1)
	for _, cited := range [][]agentloop.Evidence{
		nil, {wrong}, {missing}, {wrongObject}, {hourFact("null")}, {hourFact(`"0"`)},
		{hourFact("0.0")}, {hourFact("-1")}, {hourFact("1"), wrong},
		{good, hourFact("1")}, {hourFact("1"), good}, {good, missing},
		{{ID: "cand:item", Text: good.Text}},
		{{ID: hourFactID, Text: hourPayload}},
		{{ID: hourFactID, Text: hourFactID + " {"}},
	} {
		for _, text := range []string{zero, hourAttack} {
			if (&checker{}).ground(text, cited) == nil {
				t.Errorf("allowed %q with mismatched hours %+v", text, cited)
			}
		}
	}
	if err := (&checker{}).ground(zero, []agentloop.Evidence{wrong, good}); err != nil {
		t.Fatalf("rejected cited hours when also citing another view: %v", err)
	}
}

func TestReviewCoverageHoursParents(t *testing.T) {
	c := reversibilityFixture(t)
	c.evidence["E2"] = hourFact("0")
	const valid = "The coverage share is null with zero covered hours."
	claims := []agentloop.Claim{claim(hourWorkload, "E2"), claim(valid, "E2")}
	kept, attack := c.forCandidate("item", claims, hourAttack)
	if len(kept) != 1 || kept[0].Text != valid || attack != "" || len(c.dropped) != 2 {
		t.Fatalf("incorrect isolation: %+v, attack %q, dropped %+v", kept, attack, c.dropped)
	}
	for i, text := range []string{hourWorkload, hourAttack} {
		if c.dropped[i].Reason != agentloop.DropUngrounded || c.dropped[i].Text != text {
			t.Fatalf("unexpected drop at %d: %+v", i, c.dropped[i])
		}
	}
}

func TestReviewCoverageHoursCombinedZero(t *testing.T) {
	e := hourFact("0")
	both := e
	both.Text = strings.Replace(e.Text, "null", "0", 1)
	for _, text := range []string{
		"Both statement coverage hours and share are zero.",
		"Coverage share and covered hours are both zero.",
	} {
		c := &checker{}
		if c.ground(text, []agentloop.Evidence{e}) == nil {
			t.Fatalf("treated a null share as zero: %s", text)
		}
		if err := c.ground(text, []agentloop.Evidence{both}); err != nil {
			t.Fatalf("two observed zeros were rejected: %v", err)
		}
	}
}
