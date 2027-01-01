package rca

import (
	"testing"
	"time"
)

// The database persists each observation. No external destinations.
// TestLockNoticeDB_OnlyFreshPileups covers probe errors on the shared engine.
func TestOnCallIndependentRecoveries(t *testing.T) {
	pool, ctx := lifecycleDB(t)
	eng, _ := lifecycleEngine(t, pool)
	sink := &recordingDispatcher{}
	eng.WithDispatcher(sink)
	start := time.Now().UTC()
	now := start
	eng.now = func() time.Time { return now }
	var w BacklogWatch
	record := func(sec int, rows ...backlogSample) {
		t.Helper()
		now = start.Add(time.Duration(sec) * time.Second)
		q, s := w.group(rows, now)
		if err := eng.RecordBacklog(ctx, pool, q, s, true); err != nil {
			t.Fatalf("at %d: %v", sec, err)
		}
	}
	slot := backlogSample{slot: "shop", position: "0/B", retained: 1 << 30}
	task := backlogSample{pid: 902, started: 2, seconds: 7301}
	record(0, backlogSample{}, slot, task)
	slot.retained += 64 << 20
	record(15, backlogSample{}, task, slot)
	task.started++
	record(30, task, slot, backlogSample{})
	if n := len(sink.byType("incident_detected")); n != 3 {
		t.Fatalf("one query replacement and one stalled slot should make 3 openings, got %d", n)
	}
	record(60, backlogSample{unknown: true})
	for i := 75; i <= 135; i += 15 {
		record(i, backlogSample{}, task, backlogSample{slot: "shop"})
	}
	if len(sink.byType("incident_resolved")) != 1 || len(eng.ActiveIncidents()) != 2 ||
		!eng.MeasuredOpen("slot_stalled", "slot:shop") || len(sink.events) != 4 {
		t.Fatalf("missing slot data or query replacement changed the wrong alert: %d",
			len(sink.events))
	}
}
