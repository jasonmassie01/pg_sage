package action

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

func TestIncidentHoldStrongLockAtAnyDepth(t *testing.T) {
	for _, mode := range []string{
		"ShareLock", "ShareRowExclusiveLock", "ExclusiveLock", "AccessExclusiveLock",
	} {
		t.Run(mode, func(t *testing.T) {
			for _, node := range []string{"ddl_lock_queue", "hot_row_contention", "blocked_backlog"} {
				g := rows(probes.LockGraph,
					lockEdge(20, 5151, "ShareLock", "transactionid", "active", 61, false),
					lockEdge(30, 20, mode, "relation", "active", 60, true))
				c, why := lockCase(t, node, "pid 5151", g).derive()
				if c.PID != 0 || why == nil || why.Reason != "waiting_change" ||
					!strings.Contains(why.Detail, "Stop the waiting change first.") ||
					!strings.Contains(why.Detail, "30") || !strings.Contains(why.Detail, "5151") {
					t.Fatalf("%s with waiting change gave pid %d, reason %+v", node, c.PID, why)
				}
			}
		})
	}
}

func TestIncidentHoldChangeAlone(t *testing.T) {
	g := rows(probes.LockGraph,
		lockEdge(20, 5151, "ShareLock", "relation", "active", 60, false))
	c, why := lockCase(t, "blocked_backlog", "pid 5151", g).derive()
	if c.PID != 0 || why == nil || why.Reason != "waiting_change" ||
		!strings.Contains(why.Detail, "Process 20 waits for process 5151") {
		t.Fatalf("unprotected change: %+v, %+v", c, why)
	}
}
