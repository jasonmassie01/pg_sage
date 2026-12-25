package approvalcard

import "testing"

// The same label appears in Check-up and preflight. Bad evidence stays omitted.
func TestSummarySize(t *testing.T) {
	for size, want := range map[int64]string{-1: "", 1 << 30: "about 1.0 GB", 2684354560: "about 2.5 GB"} {
		c := Card{Predicted: Predicted{EstimatedSizeBytes: &size}}
		if got := Summary(c); got != want {
			t.Errorf("size %d: %q", size, got)
		}
	}
}
