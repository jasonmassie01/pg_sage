package rca

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/backendguard"
)

func TestLockEvidenceRetainsReaderWhenRemedyNamesAlter(t *testing.T) {
	t.Parallel()
	start := time.Unix(123, 0).UTC()
	got, ok := blockerFromDetail(map[string]any{
		"pid": 82, "root_blocker_pid": 80, "root_blocker_state": "active",
		"root_blocker_since": start.Add(time.Second), "query_start": start.Add(time.Minute),
		"backend_start": start.Add(time.Second), "query_id": int64(123),
		"queued_ddl_pid": 82, "queued_ddl_waiters": 4,
		"lock_witness": backendguard.LockWitness{ReaderPID: 80, ReaderStart: start},
	})
	if !ok || got.PID != 80 || got.QueuedDDLPID != 82 || !got.BackendStart.Equal(start) ||
		!got.QueryStart.Equal(start.Add(time.Second)) || got.QueryID != 0 {
		t.Fatalf("reader identity mixed with waiting operation: %+v", got)
	}
}
