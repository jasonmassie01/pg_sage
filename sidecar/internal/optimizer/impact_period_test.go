package optimizer

import (
	"strings"
	"testing"
)

// An independent consumer asking the public worth method for its reason
// must not interpret a withheld daily estimate as zero daily savings.
func TestImpactIntervalPartialReason(t *testing.T) {
	t.Parallel()
	w := Worth{HoursSeen: 1, WriteMsPerDay: -1, ObservedSavedMs: 6000,
		Beneficiaries: []Beneficiary{{QueryID: 11, ObservedCalls: 100, ObservedSavedMs: 6000}}}
	if reason := w.Rejection(); !strings.Contains(reason, "hour") ||
		strings.Contains(reason, "needed") || strings.Contains(reason, "0 s a day") {
		t.Fatalf("partial estimate became a daily significance judgment: %q", reason)
	}
}
