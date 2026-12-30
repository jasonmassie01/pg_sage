package rca

import (
	"strings"
	"testing"
	"time"
)

// Keep all evidence in one serial poll. Concurrent opens and resolutions
// are handled by the engine's existing persisted incident lifecycle.
func TestOnCallBacklogIdentity(t *testing.T) {
	t.Parallel()
	now := time.Unix(1800000000, 0)
	one := backlogSample{pid: 11, seconds: 8000, slot: "first", position: "0/B", retained: 3 << 30}
	two := backlogSample{pid: 21, seconds: 8000, slot: "next", position: "0/A", retained: 2 << 30}
	var w BacklogWatch
	q, first := w.observe(one, now)
	q2, _ := w.observe(two, now.Add(time.Second))
	if q.Subject == q2.Subject {
		t.Errorf("unrelated statements share one incident %q", q.Subject)
	}
	one.retained++
	_, next := w.observe(one, now.Add(15*time.Second))
	if !next.Active || first.Subject != next.Subject {
		t.Fatalf("a larger active slot hid the stalled one: %+v", next)
	}
	two.retained++
	_, second := w.observe(two, now.Add(16*time.Second))
	if !second.Active || second.Subject == next.Subject {
		t.Fatalf("unrelated slot inherited the first incident: %+v", second)
	}
	_, lost := w.observe(backlogSample{slot: "first"}, now.Add(30*time.Second))
	if lost.Known || lost.Active {
		t.Fatal("a slot without a readable position cannot establish recovery")
	}
}

func TestOnCallBacklogSelection(t *testing.T) {
	t.Parallel()
	if strings.Contains(backlogSQL, "ORDER BY s.restart_lsn, s.slot_name LIMIT 1") {
		t.Error("SQL discards all but the largest slot before progress is known")
	}
	if !strings.Contains(backlogSQL, "wal_status") || !strings.Contains(backlogSQL, "lost") ||
		!strings.Contains(backlogSQL, "unreserved") {
		t.Error("invalidated or endangered slots can disappear as if healthy")
	}
}
