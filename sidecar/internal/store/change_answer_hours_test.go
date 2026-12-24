package store

import "testing"

func TestNotNowDurationMatchesUrgency(t *testing.T) {
	for _, tc := range []struct {
		label string
		want  int
	}{
		{"now", 1}, {"plan", 168}, {"tidy", 168}, {"", 168},
	} {
		if hours := (AnswerTarget{Urgency: tc.label}).Hours(); hours != tc.want {
			t.Errorf("%q: %d hours, want %d", tc.label, hours, tc.want)
		}
	}
}
