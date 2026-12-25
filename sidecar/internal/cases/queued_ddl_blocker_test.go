package cases

import (
	"strings"
	"testing"
)

// migration-05: when the sessions queue behind an in-flight DDL that waits
// for the root blocker's lock, signalling the root blocker is the wrong
// remedy. The lock_contention incident keeps the blocker's evidence but
// offers no runnable cancel or terminate of it.
func TestQueuedDDLRootBlockerGetsNoSignal(t *testing.T) {
	for _, state := range []string{stateActive, stateIdleInTx} {
		b := activeBlocker()
		b.State = state
		b.QueuedDDLPID = 200
		b.QueuedDDLWaiters = 4
		got := ProjectIncident(lockIncident(SeverityCritical, b))
		if hasCandidate(got, "terminate_backend") {
			t.Fatalf("%s: queued-DDL root blocker got a terminate: %+v", state,
				got.ActionCandidates)
		}
		c := candidateOf(t, got, "cancel_backend")
		if c.ProposedSQL != "" || strings.Contains(c.BlockedReason, "migration_safety") ||
			!strings.Contains(c.BlockedReason, "4 sessions wait behind it") ||
			!strings.Contains(c.BlockedReason,
				"Stop the waiting change first. Process 200 waits for process 4242") {
			t.Fatalf("%s: cancel = SQL %q reason %q; want blocked, naming DDL pid 200",
				state, c.ProposedSQL, c.BlockedReason)
		}
	}
}

// Boundary: QueuedDDLPID zero is "no queued DDL", and the root blocker
// keeps its guarded cancel.
func TestZeroQueuedDDLPIDKeepsGuardedCancel(t *testing.T) {
	b := activeBlocker()
	b.QueuedDDLPID = 0
	c := candidateOf(t, ProjectIncident(lockIncident(SeverityWarning, b)), "cancel_backend")
	if c.BlockedReason != "" || !strings.Contains(c.ProposedSQL, "a.pid = 4242") {
		t.Fatalf("cancel = SQL %q reason %q, want the guarded script", c.ProposedSQL,
			c.BlockedReason)
	}
}
