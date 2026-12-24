package action

import (
	"github.com/pg-sage/sidecar/internal/sre"
	"github.com/pg-sage/sidecar/internal/sre/probes"
	"github.com/pg-sage/sidecar/internal/trouble"
)

// Require the waiting change to have the same backend_start in its
// incoming and outgoing edges. Old graphs lack the statement start and
// remain ineligible. A proposed cancel still needs approval and a recheck.
func queuedChange(root int, edges []probes.EdgeIdentity, id sre.UUID) (cancelCandidate, bool) {
	var graph []trouble.Edge
	for _, e := range edges {
		edge := trouble.Edge{Holder: e.BlockerPID, Waiter: e.WaiterPID}
		if e.LockType == "relation" {
			edge.Relation, edge.Mode = e.Relation, e.RequestedMode
		}
		graph = append(graph, edge)
	}
	d := trouble.Choose(root, graph)
	if d.PID == 0 {
		return cancelCandidate{}, false
	}
	var source probes.EdgeIdentity
	for _, e := range edges {
		if e.BlockerPID == root && e.WaiterPID == d.PID && e.StrongRelationWait() {
			source = e
		}
	}
	if source.WaiterBackendStart.IsZero() {
		return cancelCandidate{}, false
	}
	c := cancelCandidate{PID: int32(d.PID), Root: root, BackendStart: source.WaiterBackendStart,
		EvidenceIDs: []sre.UUID{id}}
	for _, e := range edges {
		if e.BlockerPID != d.PID {
			continue
		}
		if !e.BlockerBackendStart.Equal(c.BackendStart) || e.BlockerQueryStart.Before(c.BackendStart) ||
			!e.BlockerWaiting || e.BlockerState != "active" || e.WaiterBackendStart.IsZero() ||
			!c.QueryStart.IsZero() && !c.QueryStart.Equal(e.BlockerQueryStart) {
			return cancelCandidate{}, false
		}
		c.QueryStart, c.QueryID = e.BlockerQueryStart, e.BlockerQueryID
		c.Baseline.Waiters = append(c.Baseline.Waiters, Waiter{
			PID: int32(e.WaiterPID), BackendStart: e.WaiterBackendStart})
	}
	c.Baseline.Waiting = len(c.Baseline.Waiters)
	return c, c.Baseline.Waiting == d.Frees
}
