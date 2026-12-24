package cases

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/signalid"
)

// No shared state. One incident lifted at a fixed read time.
func TestIncidentUrgencyUsesOnlyObservedSignals(t *testing.T) {
	at := time.Now()
	for _, tc := range []struct {
		signal   string
		age      time.Duration
		resolved bool
		want     string
	}{
		{signalid.LogPanicServerCrash, time.Minute, false, "now"},
		{signalid.LogPanicServerCrash, time.Minute * 30, false, "note"},
		{signalid.LogPanicServerCrash, -time.Minute, false, ""},
		{signalid.LogPanicServerCrash, time.Minute, true, ""},
		{"goal_missed", time.Minute, false, "now"},
		{"goal_missed", 0, true, ""},
		{"goal_missed_unknown", 0, false, ""},
	} {
		i := SourceIncident{SignalIDs: []string{tc.signal}, LastDetectedAt: at.Add(-tc.age)}
		if tc.resolved {
			i.ResolvedAt = &at
		}
		d := map[string]any{}
		incidentPriority(i, at, d)
		if got, _ := d["urgency"].(string); got != tc.want {
			t.Fatalf("incident %+v projected %+v", tc, d)
		}
	}
}
