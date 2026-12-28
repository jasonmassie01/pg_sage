package doctor

import (
	"strings"
	"testing"
)

// No I/O in this formatter. TestDoctorDBSuperuserPassesEverySQLCheck exercises
// the live connection and exit code. These comparisons are independent.
func TestPG19DoctorCompatibilityAndCommunitySupport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		num    int
		label  string
		want   Status
		detail string
	}{
		{0, "", StatusUnknown, "could not read"},
		{139999, "13.9999", StatusFail, "14 or later"},
		{140025, "14.25", StatusPass, "2026-11-12"},
		{180007, "18.7", StatusPass, "18.7"},
		{190000, "19.0", StatusPass, "19.0"},
		{199999, "19.9999", StatusPass, "19.9999"},
		{200000, "20.0", StatusWarn, "14 to 19"},
	} {
		got := versionCheck(tc.num, tc.label)
		if got.ID != IDVersion || got.Status != tc.want ||
			!strings.Contains(got.Detail, tc.detail) {
			t.Errorf("version %q got %+v, want %s with %q", tc.label, got, tc.want, tc.detail)
		}
		if tc.num == 140025 {
			message := strings.ToLower(got.Detail + " " + got.Fix)
			if !strings.Contains(message, "community") || !strings.Contains(message, "upgrade") {
				t.Errorf("PG14 needs a community support warning and next action: %+v", got)
			}
		}
	}
}
