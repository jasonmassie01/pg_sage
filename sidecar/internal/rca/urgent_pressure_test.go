package rca

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

func TestUrgentPressureRoute(t *testing.T) {
	pool, ctx := lifecycleDB(t)
	e, _ := lifecycleEngine(t, pool)
	sink := &recordingDispatcher{}
	e.WithDispatcher(sink)
	b := BacklogBatch{Capacity: CapacitySample{At: time.Now().UTC(),
		Pressure: &collector.SessionPressure{Used: 23, Usable: 23}}}
	for i, owner := range []bool{false, true, true} {
		if err := e.RecordBacklog(ctx, pool, BacklogBatch{}, b, owner); err != nil {
			t.Fatalf("capacity poll %d: %v", i, err)
		}
		want := min(i, 1)
		if n := len(sink.byType("incident_detected")); n != want {
			t.Fatalf("owner=%t, %d openings after poll %d, want %d", owner, n, i, want)
		}
	}
}
