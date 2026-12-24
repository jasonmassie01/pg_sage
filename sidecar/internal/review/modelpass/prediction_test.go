package modelpass

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

const hotAttack = "The candidate assumes local scan counters capture all readers and " +
	"treats upper-bound write block savings as certain, overlooking hot updates that " +
	"bypass index writes, unmeasured replica usage, and null statement execution coverage."

func forecastChecker(t *testing.T) *checker {
	t.Helper()
	c := reversibilityFixture(t)
	v := dropOf("orders")
	v.ID = "item"
	v.Prediction.Metric = "index_write_blocks_per_day"
	v.Prediction.Source = "indexes.json table_writes over the pack window: one leaf block " +
		"per inserted or updated row per index (an upper bound; a HOT update writes none)"
	ev, err := candidateEvidence(v, renamer{})
	if err != nil {
		t.Fatal(err)
	}
	c.evidence["E1"] = ev
	return c
}

func TestReviewIndexForecastAttack(t *testing.T) {
	c := forecastChecker(t)
	const valid = "The predicted decrease remains an unmeasured upper bound."
	got := c.rankings([]rankItem{
		{CandidateID: "E1", Rank: 1, Decision: "needs_evidence", Attack: hotAttack,
			Claims: []agentloop.Claim{claim(valid, "E1"), claim("Coverage is missing.", "E2")}},
	})
	if len(got) != 1 || len(got[0].Claims) != 2 || got[0].Claims[0].Text != valid ||
		got[0].CandidateID != "item" || got[0].Attack != "" || len(c.dropped) != 1 ||
		c.dropped[0].Text != clip(hotAttack, 200) || c.dropped[0].Reason != agentloop.DropUngrounded {
		t.Fatalf("failed to isolate contradicted critique: %+v dropped=%+v", got, c.dropped)
	}
}

func TestReviewIndexForecastClaims(t *testing.T) {
	for _, tc := range []struct {
		text string
		keep bool
	}{
		{"The candidate ignores HOT updates.", false},
		{"The forecast overlooks heap-only tuple updates.", false},
		{"This prediction treats write savings as guaranteed.", false},
		{"The model assumes index write block savings are certain.", false},
		{"The candidate does not account for HOT updates.", false},
		{"Predicted write savings are guaranteed.", false},
		{"The proposal omits the HOT update exception.", false},
		{"It is an upper bound. The forecast ignores HOT updates.", false},
		{"The forecast treats estimated write savings as an upper bound.", true},
		{"Verify whether the prediction ignores HOT updates.", true},
		{"If the forecast ignores HOT updates, measure them.", true},
		{"The forecast does not ignore HOT updates.", true},
		{"Does the forecast overlook HOT updates?", true},
		{"The forecast ignores the actual HOT update fraction.", true},
		{"The candidate ignores replica usage.", true},
		{"The predicted write savings are not guaranteed.", true},
		{"Avoid treating write savings as certain.", true},
		{"The estimate does not treat write savings as certain.", true},
		{"The model doesn't account for HOT updates.", false},
		{"The estimate is optimistic if most updates are HOT.", true},
		{"Check actual HOT updates before removal.", true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			c := forecastChecker(t)
			got, _ := c.forCandidate("item", []agentloop.Claim{claim(tc.text, "E1")}, "")
			checkReversibilityResult(t, c, got, tc.text, tc.keep)
		})
	}
}

func TestReviewIndexForecastScope(t *testing.T) {
	const criticism = "The forecast ignores HOT updates."
	for _, tc := range []struct{ from, to string }{
		{`"candidate_id":"item"`, `"candidate_id":"other"`},
		{"index_write_blocks_per_day", "index_bytes"},
		{"a HOT update writes none", "usage unknown"},
	} {
		c := forecastChecker(t)
		ev := c.evidence["E1"]
		ev.Text = strings.Replace(ev.Text, tc.from, tc.to, 1)
		c.evidence["E1"] = ev
		got, _ := c.forCandidate("item", []agentloop.Claim{claim(criticism, "E1")}, "")
		checkReversibilityResult(t, c, got, criticism, true)
	}
	c := forecastChecker(t)
	got, _ := c.forCandidate("other", []agentloop.Claim{claim(criticism, "E3")}, "")
	checkReversibilityResult(t, c, got, criticism, true)
	got, _ = c.forCandidate("item", []agentloop.Claim{claim(criticism, "E2")}, "")
	checkReversibilityResult(t, c, got, criticism, false)
}
