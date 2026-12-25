package executor

import (
	"strings"
	"testing"
)

func TestIdleSignalHasAStatementLocalBlockingCheck(t *testing.T) {
	for _, pin := range []string{"a.backend_start = $6", "a.state_change=$7", "a.xact_start=$8",
		"w.pid=$9", "w.backend_start=$10", "w.datname=current_database()", "pg_blocking_pids(w.pid)",
		"a.state='idle in transaction'", "NOT r.rolsuper", "NOT ILIKE '%pg_sage%'",
		"a.query_start = $2", "a.application_name = $4", "LEFT(a.query, 200) = $5"} {
		if !strings.Contains(terminateIdleBackendSQL, pin) {
			t.Errorf("missing %s", pin)
		}
	}
	if strings.Contains(terminateMatchingBackendSQL, "idle in transaction") {
		t.Fatal("runaway termination scope widened")
	}
}
