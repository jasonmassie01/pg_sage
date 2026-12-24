package executor

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// CancelFor only targets live runs of the requested principal on this executor.
// "*" is the explicit all-agents scope. Human actions have no principal.
// The stop does not latch the database-wide emergency stop.
func (e *Executor) CancelFor(ctx context.Context, principal string) (int, error) {
	if principal == "" {
		return 0, errors.New("an agent stop needs a principal or an explicit all-agents scope")
	}
	stop, cancel := context.WithTimeout(ctx, defaultInFlightWait)
	defer cancel()
	cause := emergencyStopCause("agent stop")
	var runs []*inflightRun
	for _, r := range e.inflight.snapshot() {
		if r.agent != "" && (principal == "*" || r.agent == principal) {
			runs = append(runs, r)
		}
	}
	stopped := cancelRuns(stop, cause, runs)
	recancelUntilEnded(stop, cause, stopped)
	var ended int
	var failure error
	for run, err := range stopped {
		if runEnded(stop, run) {
			ended++
		} else {
			err = errors.Join(err, fmt.Errorf("agent work has not ended: %w", stop.Err()))
		}
		failure = errors.Join(failure, err)
	}
	return ended, failure
}

// StopAgentRun interrupts only this call. A peer can request a stop while the
// application still holds the principal's row lock on the control database.
func StopAgentRun(ctx context.Context) error {
	r, _ := ctx.Value(inflightKey{}).(*inflightRun)
	if r == nil || r.agent == "" {
		return errors.New("missing active agent change")
	}
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	return r.stop(stop, emergencyStopCause("agent controls requested a stop"))
}
