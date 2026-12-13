package testdb

import (
	"context"
	"fmt"
	"testing"
)

// activityReads are the functions that take a backend's snapshot of every
// session's activity: pg_stat_activity and the pg_stat_progress_* views.
var activityReads = map[string]bool{"pg_stat_get_activity": true,
	"pg_stat_get_progress_info": true, "pg_stat_get_backend_idset": true}

// planStep is one node on the way down a plan and the child taken from it
// (-1 at the node the path leads to).
type planStep struct {
	node  *PlanNode
	child int
}

// LocksReadFirst checks that plan (EXPLAIN (VERBOSE, FORMAT JSON)) reads
// pg_locks before any session's activity. A backend takes one snapshot of
// every session's activity per transaction, at its first activity read,
// while pg_locks is read live, and a plan may read either first. With the
// lock rows read first, a lock row whose holder has no activity row is a
// holder that has exited; with the activity read first, it may be a
// session that started in between, pg_sage's or the application's. It
// wants:
//   - one read of pg_locks (pg_lock_status reads every lock at its first
//     row);
//   - the holders' activity read by their pid, pg_stat_get_activity(l.pid)
//     for lock alias l: the pid comes out of the lock read;
//   - any other activity read (pg_stat_activity, a progress view) in a
//     later member of the Append (UNION ALL) the lock read is in: an
//     Append runs its members one after another.
func LocksReadFirst(plan PlanNode) error {
	var locks, reads [][]planStep
	walkSteps(&plan, nil, func(n *PlanNode, path []planStep) {
		switch {
		case n.NodeType != "Function Scan":
		case n.Function == "pg_lock_status":
			locks = append(locks, path)
		case activityReads[n.Function]:
			reads = append(reads, path)
		}
	})
	if len(locks) != 1 {
		return fmt.Errorf("the plan reads pg_locks %d times, want once", len(locks))
	}
	byPid := "pg_stat_get_activity(" + leaf(locks[0]).Alias + ".pid)"
	holders := 0
	for _, read := range reads {
		if leaf(read).FunctionCall == byPid {
			holders++
			continue
		}
		if err := readAfter(locks[0], read); err != nil {
			return err
		}
	}
	if holders == 0 {
		return fmt.Errorf("no lock holder's activity is read by its pid (%s)", byPid)
	}
	return nil
}

// readAfter returns nil when the read at the end of path read runs after
// the lock read at the end of lock: both in members of one Append, the
// lock read's first.
func readAfter(lock, read []planStep) error {
	call := leaf(read).FunctionCall
	for d := 0; d < len(lock) && d < len(read); d++ {
		i, j := lock[d].child, read[d].child
		if i == j {
			continue
		}
		at := lock[d].node
		if i < 0 || j < 0 {
			break
		}
		if at.NodeType == "Append" && at.Plans[i].Parent == "Member" &&
			at.Plans[j].Parent == "Member" && i < j {
			return nil
		}
		return fmt.Errorf("%s meets the pg_locks read under %s, which may run it "+
			"first: read activity by a lock row's pid or in a later UNION ALL branch",
			call, at.NodeType)
	}
	return fmt.Errorf("%s and the pg_locks read are one inside the other: read "+
		"activity by a lock row's pid or in a later UNION ALL branch", call)
}

// walkSteps calls visit with every node of the plan and the path to it.
func walkSteps(n *PlanNode, path []planStep, visit func(*PlanNode, []planStep)) {
	visit(n, append(append([]planStep(nil), path...), planStep{node: n, child: -1}))
	for i := range n.Plans {
		down := append(append([]planStep(nil), path...), planStep{node: n, child: i})
		walkSteps(&n.Plans[i], down, visit)
	}
}

func leaf(path []planStep) *PlanNode { return path[len(path)-1].node }

// AssertLocksReadFirst explains sql with args through q, the way the code
// under test reads it, and fails t unless LocksReadFirst holds.
func AssertLocksReadFirst(t testing.TB, q Querier, sql string, args ...any) {
	t.Helper()
	plan, err := Explain(context.Background(), q, "VERBOSE", sql, args...)
	if err != nil {
		t.Fatalf("explain the lock read: %v", err)
		return
	}
	if err := LocksReadFirst(plan); err != nil {
		t.Fatalf("%v; plan:\n%s", err, plan)
	}
}
