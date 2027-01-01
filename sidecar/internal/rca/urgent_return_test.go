package rca

import (
	"strings"
	"testing"
	"time"
)

// Use one watch with a real incident store. The receiver never sends externally.
func TestUrgentSlotLossAndReturn(t *testing.T) {
	pool, ctx := lifecycleDB(t)
	e, _ := lifecycleEngine(t, pool)
	sink := &recordingDispatcher{}
	e.WithDispatcher(sink)
	start := time.Now().UTC()
	now := start
	e.now = func() time.Time { return now }
	var w BacklogWatch
	record := func(sec int, rows ...backlogSample) {
		t.Helper()
		now = start.Add(time.Duration(sec) * time.Second)
		q, s := w.group(rows, now)
		if err := e.RecordBacklog(ctx, pool, q, s, true); err != nil {
			t.Fatalf("poll %d: %v", sec, err)
		}
	}
	risk := backlogSample{slot: "exports", retained: 3 << 30, status: "unreserved"}
	lost := backlogSample{slot: "exports", retained: -1, status: "lost"}
	record(0, backlogSample{}, risk)
	first := e.ActiveIncidents()
	if len(first) != 1 || !strings.Contains(first[0].RootCause, "at risk") {
		t.Fatal("missing risk")
	}
	record(15, backlogSample{}, lost)
	open := e.ActiveIncidents()
	if len(open) != 1 || open[0].ID != first[0].ID || !strings.Contains(open[0].RootCause, "lost") ||
		len(sink.byType("incident_detected")) != 1 {
		t.Fatalf("loss not shown in place: %+v", open)
	}
	record(30, backlogSample{})
	record(45, backlogSample{unknown: true})
	record(90, backlogSample{})
	if !e.MeasuredOpen("slot_stalled", "slot:exports") {
		t.Fatal("gap cleared loss")
	}
	for sec := 105; sec <= 150; sec += 15 {
		record(sec, backlogSample{})
	}
	if len(e.ActiveIncidents()) != 0 || len(sink.byType("incident_resolved")) != 1 {
		t.Fatal("one observed quiet minute did not clear loss")
	}
	record(1950, backlogSample{}, lost)
	later := e.ActiveIncidents()
	if len(later) != 1 || later[0].ID == first[0].ID || len(sink.byType("incident_detected")) != 2 {
		t.Fatalf("recurrence after a quiet half hour: %+v", later)
	}
}
