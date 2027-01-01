package rubric

import (
	"strings"
	"testing"
	"time"
)

func TestPG19TruthReviewUsesInclusiveSupport(t *testing.T) {
	t.Parallel()
	end := time.Date(2031, 11, 19, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		offset time.Duration
		want   Status
	}{
		{0, StatusWarn}, {12 * time.Hour, StatusWarn}, {24*time.Hour - time.Nanosecond, StatusWarn},
		{24 * time.Hour, StatusFail},
	} {
		got := settingResult(SettingsInput{ServerVersionNum: 190004}, "server_version_eol",
			end.Add(tc.offset))
		if got.Status != tc.want || !strings.Contains(got.Reason, "2031-11-19") ||
			len(got.Evidence) != 1 {
			t.Errorf("at %v: got %+v, want %s", tc.offset, got, tc.want)
		}
	}
}
