package permission_test

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/permission"
)

const day = 24 * time.Hour

var today = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return today.Add(-d) }

func TestLearningDay(t *testing.T) {
	for _, c := range []struct {
		started time.Time
		want    int
	}{
		{time.Time{}, 0}, {today.Add(time.Hour), 0}, {today, 1}, {ago(day - 1), 1},
		{ago(3 * day), 4}, {ago(7*day - 1), 7}, {ago(7 * day), 8}, {ago(400 * day), 401},
	} {
		if got := permission.LearningDay(c.started, today); got != c.want {
			t.Errorf("started %s: day %d, want %d", c.started, got, c.want)
		}
	}
}

func TestSteppedBack(t *testing.T) {
	for name, c := range map[string]struct {
		undone []time.Time
		want   bool
	}{
		"none":              {nil, false},
		"one":               {[]time.Time{ago(day)}, false},
		"two":               {[]time.Time{ago(day), ago(30*day - 1)}, true},
		"second too old":    {[]time.Time{ago(day), ago(30 * day)}, false},
		"one in the future": {[]time.Time{ago(day), today.Add(day)}, false},
	} {
		if got := permission.SteppedBack(c.undone, today); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestShouldOffer(t *testing.T) {
	never := time.Time{}
	for name, c := range map[string]struct {
		level             permission.Permission
		started, declined time.Time
		want              bool
	}{
		"day 7":                {permission.AskMe, ago(7*day - 1), never, false},
		"day 8":                {permission.AskMe, ago(7 * day), never, true},
		"watch only":           {permission.Watch, ago(30 * day), never, false},
		"already at act":       {permission.ActFor, ago(30 * day), never, false},
		"declined 29 days ago": {permission.AskMe, ago(90 * day), ago(29 * day), false},
		"declined 30 days ago": {permission.AskMe, ago(90 * day), ago(30 * day), true},
	} {
		if got := permission.ShouldOffer(c.level, c.started, c.declined, today); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
