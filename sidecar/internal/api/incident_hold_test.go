package api

import "testing"

// The Cases API decodes an already persisted JSON row without shared state.
func TestIncidentHoldPreservesQueuedWaiters(t *testing.T) {
	got := incidentBlockerFromAny(map[string]any{
		"pid": float64(8934), "queued_ddl_pid": float64(8941), "queued_ddl_waiters": float64(4),
	})
	if got == nil || got.PID != 8934 || got.QueuedDDLPID != 8941 || got.QueuedDDLWaiters != 4 {
		t.Fatalf("decoded blocker = %+v", got)
	}
	if b := incidentBlockerFromAny(nil); b != nil {
		t.Fatalf("nil blocker became %+v", b)
	}
}
