package sre

import (
	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/signalid"
	"testing"
	"time"
)

func TestTriggerPerLockCause(t *testing.T) {
	start := time.Unix(1700000000, 0)
	b := &cases.IncidentBlocker{PID: 4, BackendStart: start, QueryStart: start.Add(time.Second)}
	x := cases.SourceIncident{ID: "incident-1", DatabaseName: "sales", SignalIDs: []string{signalid.LockContention},
		CausalChain: []cases.IncidentChainLink{{Blocker: b}}}
	a := incidentTrigger(x, TriggerLock)
	if a.IdempotencyKey != incidentTrigger(x, TriggerLock).IdempotencyKey {
		t.Fatal("unstable trigger")
	}
	b.QueryStart = start.Add(time.Minute)
	c := incidentTrigger(x, TriggerLock)
	if a.IdempotencyKey == c.IdempotencyKey || a.IncidentID != c.IncidentID {
		t.Fatalf("changed statement must be reinvestigated: %+v / %+v", a, c)
	}
}
