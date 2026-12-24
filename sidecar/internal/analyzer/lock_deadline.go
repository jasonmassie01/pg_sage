package analyzer

import (
	"time"

	"github.com/pg-sage/sidecar/internal/trouble"
	"github.com/pg-sage/sidecar/internal/urgency"
)

// Guarded by the observer mutex. Any number of observations may supersede
// one another before Run picks up the single change notification.
type lockSchedule struct {
	revision uint64
	reached  bool
	at       time.Time
	changed  chan struct{}
}

func (s *lockSchedule) observe(chains []LockChain, now time.Time) {
	s.revision++
	s.reached = false
	var earliest time.Time
	for _, chain := range chains {
		if chain.OnlyAdvisory || chain.OldestWaitSince.IsZero() ||
			!trouble.Alert(urgency.LockWaitThreshold, chain.TotalBlocked, chain.StrongWaitPID) {
			continue
		}
		due := chain.OldestWaitSince.Add(urgency.LockWaitThreshold)
		if !due.After(now) {
			s.reached = true
		} else if earliest.IsZero() || due.Before(earliest) {
			earliest = due
		}
	}
	if !earliest.Equal(s.at) {
		s.at = earliest
		select {
		case s.changed <- struct{}{}:
		default:
		}
	}
}

// Sample returns the observation revision and whether a chain met the actual
// waiting threshold. A short wait does not require publication or clearance.
func (o *LockChainObserver) Sample() (uint64, bool) {
	if o == nil {
		return 0, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.deadlines.revision, o.deadlines.reached
}

// AlertChanged is notified when the earliest future deadline moves.
func (o *LockChainObserver) AlertChanged() <-chan struct{} {
	if o == nil || o.interval <= 0 {
		return nil
	}
	return o.deadlines.changed
}

// AlertDeadline is the next time it is useful to check a known wait.
func (o *LockChainObserver) AlertDeadline() time.Time {
	if o == nil || o.interval <= 0 {
		return time.Time{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.deadlines.at
}
