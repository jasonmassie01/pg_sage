package report

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// Pure projection over a value, without shared state, database calls or a scheduler.
// The grade handler tests exercise the wire response and read receipts separately.
func TestReportCarriesTheExactGradeIdentityBeyondSafeIntegers(t *testing.T) {
	for _, tc := range []struct {
		id   int64
		want string
	}{
		{0, ""}, {-1, ""}, {12, ""}, {1<<53 - 1, ""},
		{1 << 53, "9007199254740992"}, {1<<53 + 1, "9007199254740993"},
		{math.MaxInt64, "9223372036854775807"},
	} {
		data, err := json.Marshal(FromRun(rubric.Run{ID: tc.id}))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			ID   int64   `json:"run_id"`
			Text *string `json:"run_id_text"`
		}
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got.ID != tc.id || (tc.want == "") != (got.Text == nil) ||
			(got.Text != nil && *got.Text != tc.want) {
			t.Errorf("report does not preserve exact identity %d: %s", tc.id, data)
		}
	}
}
