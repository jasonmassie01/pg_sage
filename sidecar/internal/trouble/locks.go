// Package trouble relates concrete observations to incidents. It never
// authorizes an action or executes SQL.
package trouble

import (
	"github.com/pg-sage/sidecar/internal/urgency"
	"time"
)

type Edge struct {
	Holder, Waiter int
	Relation, Mode string
}

type Change struct{ PID, Frees int }

func Alert(age time.Duration, waiters, strong int) bool {
	if strong != 0 && waiters <= 1 {
		return false
	}
	level, _, _, _ := urgency.Of(urgency.Signal{Fact: urgency.LockWait{
		Waiters: waiters, Longest: age}})
	return level == urgency.Now
}

// Choose returns only a queued strong request that releasing would
// unblock at least one observed session on the same relation.
func Choose(root int, edges []Edge) Change {
	var best Change
	for _, change := range edges {
		if change.Holder != root || change.Waiter <= 0 || change.Relation == "" {
			continue
		}
		seen := map[int]bool{}
		for _, e := range edges {
			if e.Holder != change.Waiter || e.Relation != change.Relation || e.Waiter <= 0 ||
				!conflicting(change.Mode, e.Mode) {
				continue
			}
			seen[e.Waiter] = true
		}
		for _, e := range edges {
			if e.Holder != change.Waiter {
				delete(seen, e.Waiter)
			}
		}
		if n := len(seen); n > best.Frees || n == best.Frees && change.Waiter < best.PID {
			best = Change{change.Waiter, n}
		}
	}
	return best
}

// PostgreSQL table lock conflicts, restricted to DDL-strength requests.
func conflicting(held, requested string) bool {
	if requested == "" {
		return false
	}
	switch held {
	case "AccessExclusiveLock":
		return true
	case "ExclusiveLock":
		return requested != "AccessShareLock"
	case "ShareRowExclusiveLock":
		return requested != "AccessShareLock" && requested != "RowShareLock"
	case "ShareLock":
		return requested != "AccessShareLock" && requested != "RowShareLock" &&
			requested != "ShareLock"
	}
	return false
}
