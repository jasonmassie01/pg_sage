package rca

import (
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/signalid"
)

// The collector reports failed reads as absent. Exercise the real engine without I/O.
func TestOnCallUrgentCapacityEvidence(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	full := &collector.SessionPressure{Used: 97, Usable: 97, Waiting: 6}
	for _, tc := range []struct {
		name string
		p    *collector.SessionPressure
		at   time.Time
		want bool
	}{
		{"full", full, now.Add(-2 * time.Second), true},
		{"over", &collector.SessionPressure{Used: 98, Usable: 97}, now, true},
		{"one free", &collector.SessionPressure{Used: 96, Usable: 97}, now, false},
		{"failed read", nil, now, false},
		{"empty", &collector.SessionPressure{}, now, false},
		{"invalid", &collector.SessionPressure{Used: 50, Usable: -1}, now, false},
		{"old", full, now.Add(-16 * time.Second), false},
		{"future", full, now.Add(time.Second), false},
		{"undated", full, time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEngine()
			e.databaseName = "orders"
			sample := CapacitySample{At: tc.at, Pressure: tc.p}
			changed := e.observeCapacity(sample, now)
			open := e.ActiveIncidents()
			if changed != tc.want || len(open) > 1 || (len(open) == 1) != tc.want {
				t.Fatalf("changed=%v, open=%+v", changed, open)
			}
			if !tc.want {
				return
			}
			got := open[0]
			if got.RootCause != "No usable connection slots remain." || got.Severity != "critical" ||
				got.DatabaseName != "orders" || !got.DetectedAt.Equal(tc.at) ||
				!containsSignal(got.SignalIDs, signalid.ConnectionsHigh) ||
				len(got.CausalChain) != 1 || got.CausalChain[0].Evidence != connectionEvidence(tc.p) {
				t.Fatalf("wrong capacity evidence: %+v", got)
			}
		})
	}
}

func TestOnCallUrgentCapacitySharesIncident(t *testing.T) {
	t.Parallel()
	e := newTestEngine()
	now := time.Now().UTC()
	full := &collector.SessionPressure{Used: 47, Usable: 47}
	m := CapacitySample{At: now, Pressure: full}
	e.SetClusterOwner(false)
	if e.observeCapacity(m, now) || len(e.ActiveIncidents()) != 0 {
		t.Fatal("a second database paged for the same cluster")
	}
	e.SetClusterOwner(true)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.observeCapacity(m, now)
		}()
	}
	wg.Wait()
	first := e.ActiveIncidents()
	if len(first) != 1 || first[0].OccurrenceCount != 1 {
		t.Fatalf("repeated urgent checks counted as analyzer cycles: %+v", first)
	}
	s := &Signal{ID: signalid.LogConnectionRefused, Severity: "critical", FiredAt: now}
	touched, _ := e.recordLogSignals([]*Signal{s})
	if len(touched) != 1 || touched[0].ID != first[0].ID {
		t.Fatalf("log path did not share the capacity incident: %+v", touched)
	}
	curr := quietSnapshot()
	curr.CollectedAt = now.Add(time.Second)
	curr.System.Pressure = full
	sig := &Signal{ID: signalid.ConnectionsHigh, Severity: "critical", FiredAt: curr.CollectedAt}
	slow := e.treeConnectionsHigh(sig, nil, curr, nil, nil)
	slow.DatabaseName = e.databaseName
	e.dedup(&slow)
	got := e.ActiveIncidents()
	if len(got) != 1 || got[0].ID != first[0].ID || !got[0].LastDetectedAt.Equal(curr.CollectedAt) {
		t.Fatalf("snapshot split or lost the capacity incident: %+v", got)
	}
}

func TestOnCallUrgentCapacityRecovery(t *testing.T) {
	t.Parallel()
	e := newTestEngine()
	e.gracePeriodLeft = 0 // Exercise recovery after the engine's startup grace period.
	now := time.Now().UTC()
	m := CapacitySample{At: now, Pressure: &collector.SessionPressure{Used: 22, Usable: 22}}
	if !e.observeCapacity(m, now) {
		t.Fatal("missed urgent sample")
	}
	fired := e.consumeFastFired(nil)
	if !fired[signalid.ConnectionsHigh] {
		t.Fatal("next analyzer cycle could resolve a fresh capacity alert")
	}
	e.autoResolve(fired)
	e.autoResolve(e.consumeFastFired(nil))
	if len(e.ActiveIncidents()) != 1 {
		t.Fatal("one quiet cycle resolved capacity early")
	}
	e.autoResolve(e.consumeFastFired(nil))
	if len(e.ActiveIncidents()) != 0 {
		t.Fatal("normal recovery left a stuck urgent incident")
	}
}
