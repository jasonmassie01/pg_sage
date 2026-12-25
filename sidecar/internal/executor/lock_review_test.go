package executor

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/backendguard"
)

func TestLockActionRefusesStaleAndMissingWitness(t *testing.T) {
	t.Parallel()
	e := &Executor{}
	for _, q := range []string{terminateIdleBackendSQL, cancelWaitingBackendSQL} {
		for _, pin := range []string{"a.usesysid", "a.datid", "a.usename", "NOT r.rolsuper",
			"pg_signal_backend", "w.query_start", "pg_blocking_pids(w.pid)", "l.waitstart",
			"a.backend_start", "a.query_start", "a.application_name", "w.backend_start"} {
			if !strings.Contains(q, pin) {
				t.Errorf("missing %s", pin)
			}
		}
	}
	for _, pin := range []string{"AccessExclusiveLock", "pg_blocking_pids(a.pid)",
		"reader.backend_start", "pg_cancel_backend", "a.wait_event_type='Lock'"} {
		if !strings.Contains(cancelWaitingBackendSQL, pin) {
			t.Errorf("missing ALTER target pin %s", pin)
		}
	}
	i := &backendguard.IdleBlock{WaiterPID: 423, WaiterStart: time.Now()}
	v := backendSignalEvidence{PID: 42, Idle: i}
	if err := e.endIdleBlock(t.Context(), v); !errors.Is(err, ErrBackendEvidenceStale) {
		t.Fatalf("unverified idle session: %v", err)
	}
	v.Idle = nil
	if err := e.cancelWaitingChange(t.Context(), v); !errors.Is(err, ErrBackendEvidenceStale) {
		t.Fatalf("unverified change: %v", err)
	}
}
