package agentposture

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/urgency"
)

func TestPG19TruthLastDayIsStillSupported(t *testing.T) {
	t.Parallel()
	end := time.Date(2031, 11, 19, 0, 0, 0, 0, time.UTC)
	offsets := []time.Duration{0, 12 * time.Hour, 24*time.Hour - time.Nanosecond, 24 * time.Hour}
	for _, offset := range offsets {
		f, ok := eolFinding(190004, end.Add(offset))
		priority, _, _, why := urgency.Of(f.priority)
		past := offset >= 24*time.Hour
		if !ok || priority != urgency.Plan || !strings.Contains(f.Detail, "2031-11-19") ||
			strings.Contains(f.Detail, "reached end of life") != past ||
			strings.Contains(why, "gets no more fixes") != past {
			t.Errorf("after %v: present=%t detail=%q urgency=%v why=%q",
				offset, ok, f.Detail, priority, why)
		}
	}
}
