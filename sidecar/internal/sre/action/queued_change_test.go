package action

import (
	"testing"
	"time"
)

func TestQueuedChangeRequiresMatchingStatementEvidence(t *testing.T) {
	g := activeDDLGraph()
	q := deriveStart.Add(30 * time.Second)
	g.Rows[1]["blocker_query_start"] = q
	g.Rows[1]["blocker_backend_start"] = g.Rows[0]["waiter_backend_start"]
	c, why := lockCase(t, "ddl_lock_queue", "pid 5151", g).derive()
	if why != nil || c.PID != 20 || !c.QueryStart.Equal(q) || c.Root != 5151 ||
		c.Baseline.Waiting != 1 || c.Baseline.Waiters[0].PID != 30 {
		t.Fatalf("%+v / %+v", c, why)
	}
	g.Rows = append(g.Rows, lockEdge(30, 99, "AccessShareLock", "relation", "active", 2, false))
	if v, why := lockCase(t, "ddl_lock_queue", "pid 5151", g).derive(); v.PID != 0 || why == nil {
		t.Fatalf("shared holder released: %+v / %+v", v, why)
	}
}
