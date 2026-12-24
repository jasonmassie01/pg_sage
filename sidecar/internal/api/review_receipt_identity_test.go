package api

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// This pure API projection is followed by the existing view route tests,
// including concurrent receipts, missing users and real database permissions.
func TestReviewGradeReturnsExactReceiptIDOnlyWhenNeeded(t *testing.T) {
	for _, tc := range []struct {
		id   int64
		want string
	}{
		{0, ""}, {12, ""}, {1<<53 - 1, ""},
		{1 << 53, "9007199254740992"}, {math.MaxInt64, "9223372036854775807"},
	} {
		body, err := json.Marshal(buildReviewGrade([]rubric.Run{{ID: tc.id}}, nil))
		var data struct {
			ID  string     `json:"latest_id_text"`
			Run rubric.Run `json:"latest"`
		}
		if err != nil || json.Unmarshal(body, &data) != nil ||
			data.ID != tc.want || data.Run.ID != tc.id {
			t.Fatalf("run %d exact=%q fallback=%d, want %s, %v",
				tc.id, data.ID, data.Run.ID, tc.want, err)
		}
	}
}
