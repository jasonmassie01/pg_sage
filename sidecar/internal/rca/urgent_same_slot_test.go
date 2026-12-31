package rca

import (
	"testing"
	"time"
)

// The log and catalog observers share the engine and one per-slot incident.
// Missing evidence and truncated lists are covered in the watcher tests.
func TestUrgentSlotOneIncident(t *testing.T) {
	t.Parallel()
	for _, logFirst := range []bool{true, false} {
		e := newTestEngine()
		w := BacklogWatch{}
		at := time.Now().UTC()
		r := backlogSample{slot: "billing", status: "lost", retained: -1}
		_, m := w.observe(r, at)
		log := &Signal{ID: "log_replication_slot_inactive", FiredAt: at, Severity: "warning",
			Metrics: map[string]any{"slot_name": "billing"}}
		inc := logTreeReplicationSlot(log)
		if logFirst {
			e.dedup(&inc)
		}
		if !e.observeMeasured(m) {
			t.Fatalf("lost slot observation dropped, log first=%t", logFirst)
		}
		if !logFirst {
			e.dedup(&inc)
		}
		open := e.ActiveIncidents()
		if len(open) != 1 || len(open[0].AffectedObjects) != 1 ||
			open[0].AffectedObjects[0] != "slot:billing" {
			t.Fatalf("log first=%t should have one named incident, got %d", logFirst, len(open))
		}
		_, s := w.group([]backlogSample{{}}, at.Add(time.Second))
		changes := s.Changes(open)
		if len(changes) != 1 || changes[0].Active || !changes[0].Known {
			t.Fatalf("absent slot is missing a clean sample: %+v", changes)
		}
		log.Metrics["slot_name"] = "sales"
		other := logTreeReplicationSlot(log)
		e.dedup(&other)
		if len(e.ActiveIncidents()) != 2 {
			t.Fatal("two lost slots collapsed")
		}
	}
}
