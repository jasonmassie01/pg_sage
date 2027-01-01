package rca

import (
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/signalid"
)

// BacklogInterval also bounds the age of a capacity reading when it is recorded.
const BacklogInterval = 15 * time.Second

// Full capacity shares an incident with the regular snapshot and refusal logs.
// Let the analyzer own recovery. A missing or partial poll cannot clear it.
func (e *Engine) observeCapacity(sample CapacitySample, now time.Time) bool {
	p := sample.Pressure
	if p == nil || p.Usable <= 0 || p.Used < p.Usable ||
		sample.At.IsZero() || sample.At.After(now) || now.Sub(sample.At) > BacklogInterval {
		return false
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.ClusterOwner() {
		return false
	}
	curr := &collector.Snapshot{CollectedAt: sample.At}
	curr.System.Pressure = p
	sig := &Signal{ID: signalid.ConnectionsHigh, Severity: "critical", FiredAt: sample.At}
	inc := e.treeConnectionsHigh(sig, nil, curr, nil, nil)
	inc.DatabaseName = e.databaseName
	inc.liveEvidence = true
	if open, ok := e.openByIdentity(identityString(&inc)); ok && lastSeen(&open).After(sample.At) {
		return false
	}
	e.observe(&inc)
	e.markFired(sig.ID)
	return true
}
