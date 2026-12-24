package briefing

import (
	"github.com/pg-sage/sidecar/internal/config"
	"testing"
	"time"
)

func TestWeeklyMissedRunAndOff(t *testing.T) {
	zone := time.FixedZone("install", -6*3600)
	monday := time.Date(2026, 12, 21, 9, 0, 0, 0, zone)
	for _, tc := range []struct {
		at   time.Duration
		want bool
	}{
		{-1, false}, {0, true}, {24 * time.Hour, true}, {48*time.Hour - time.Second, true}, {48 * time.Hour, false},
	} {
		got, ok := weeklyDue("0 9 * * 1", monday.Add(tc.at), time.Time{})
		if ok != tc.want || ok && !got.Equal(monday) {
			t.Errorf("%v got %v ok %t", tc.at, got, ok)
		}
	}
	if _, ok := weeklyDue("0 9 * * 1", monday.Add(time.Hour), monday); ok {
		t.Fatal("duplicate")
	}
	if _, ok := weeklyDue("0 9 * * 5", monday, time.Time{}); ok {
		t.Fatal("Friday fired Monday")
	}
	if err := ValidateSchedule("off"); err != nil {
		t.Fatal(err)
	}
	w := new(Worker)
	if err := w.Reconfigure(config.BriefingConfig{Schedule: "off"}); err != nil || w.ShouldRun(monday) {
		t.Fatal("off still runs")
	}
}
