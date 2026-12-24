package modelpass

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/agentloop"
)

// Mixed report wording from the corrected panel. These assertions bind the
// coordinated subjects only, never an unrelated time field elsewhere.
func TestReviewCoverageHourSubject(t *testing.T) {
	const observed = "Statement coverage share and observed hours are null in the " +
		"coverage summary, leaving workload completeness uncertain despite " +
		"continuous local index counter history."
	for _, tc := range []struct {
		text  string
		valid bool
	}{
		{observed, false},
		{"Coverage share and total recorded hours are both null.", false},
		{"Recorded hours and statement coverage share remain null.", false},
		{"The observed coverage hours and estimated execution share were null.", false},
		{"The coverage summary shows share and observed hours are null.", false},
		{"Covered execution share as well as sampled hours are null.", false},
		{"The statement coverage share and number of observed hours are zero.", false},
		{"Coverage share, and measured hours, are null.", false},
		{"Measured coverage hours and statement execution share are null.", false},
		{"Coverage share and observed hours are zero.", false},
		{"Both coverage share and observed hours are null.", false},
		{"Statement coverage share is null, with zero observed hours.", true},
		{"Statement coverage share is null and covered hours are zero.", true},
		{"Statement coverage share and estimated wait hours are null.", true},
		{"Statement coverage share and CPU hours are null.", true},
		{"Coverage share and review_hourly observed hours are null.", true},
		{"Predicted share and observed hours are null.", true},
		{"Coverage is unknown. Share and observed hours are null.", true},
		{"Statement coverage share and recorded hours are not null.", true},
		{"If coverage share and observed hours are null, verify the source.", true},
		{"Are the measured coverage share and observed hours null?", true},
		{"Coverage share is null while the read history spans few hours.", true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			t.Parallel()
			err := (&checker{}).ground(tc.text, []agentloop.Evidence{hourFact("0")})
			if (err == nil) != tc.valid {
				t.Errorf("valid=%t, err=%v", tc.valid, err)
			}
		})
	}
}
