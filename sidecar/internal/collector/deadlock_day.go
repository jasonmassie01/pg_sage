package collector

import "time"

type deadlockObservation struct {
	at    time.Time
	count int64
}

// Carry forward positive deltas only. A reset or a missing interval
// invalidates the window. A published snapshot is never mutated.
func markDeadlocks(prev, cur *Snapshot) {
	s := &cur.System
	at := cur.CollectedAt
	if prev == nil || s.Interval == nil || s.Interval.Deadlocks == nil ||
		*s.Interval.Deadlocks < 0 || !at.After(prev.CollectedAt) ||
		at.Sub(prev.CollectedAt) > 24*time.Hour {
		return
	}
	s.deadlockFrom = prev.System.deadlockFrom
	if s.deadlockFrom.IsZero() {
		s.deadlockFrom = prev.CollectedAt
	}
	cutoff := at.Add(-24 * time.Hour)
	for _, point := range prev.System.deadlockHistory {
		if point.at.After(cutoff) {
			s.deadlockHistory = append(s.deadlockHistory, point)
			s.DeadlocksDay += point.count
		}
	}
	if n := *s.Interval.Deadlocks; n > 0 {
		s.DeadlocksDay += n
		s.deadlockHistory = append(s.deadlockHistory, deadlockObservation{at, n})
	}
	s.DeadlocksKnown = !s.deadlockFrom.After(cutoff) || s.DeadlocksDay >= 5
}
