package executor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/store"
)

// StartApproved takes ownership of a reserved slot. Shutdown waits for the
// owner as it does for monitors. Cancellation of the HTTP request is not a
// cancellation of the approved operation.
func (e *Executor) StartApproved(ctx context.Context, a store.QueuedAction, user int,
	release func(), reply func(context.Context, ApprovedRun, error)) {
	ctx = context.WithoutCancel(ctx)
	run := func() {
		defer release()
		stop := e.changeHeartbeat(ctx, a.ID)
		defer stop()
		result, err := e.RunApprovedAction(ctx, a, user)
		reply(ctx, result, err)
	}
	if !e.startRollbackMonitor(run) {
		defer release()
		reply(ctx, ApprovedRun{}, errors.New("sidecar shutting down before the change started"))
	}
}

func (e *Executor) changeHeartbeat(ctx context.Context, id int) func() {
	finish := store.KeepChangeActive(ctx)
	work, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		as := store.NewActionStore(e.controlDB())
		for {
			select {
			case <-work.Done():
				return
			case <-ticker.C:
				beat, cancel := context.WithTimeout(work, 4*time.Second)
				err := as.ChangeHeartbeat(beat, id)
				cancel()
				if err != nil && work.Err() == nil {
					e.logFn("executor", "heartbeat of change %d: %v", id, err)
				}
			}
		}
	}()
	return func() { stop(); <-done; finish() }
}

// CompleteApproved retries only the acknowledgement. A statement is never
// replayed after a lost reply. The ordinary path settles inside settleAttempt.
func (e *Executor) CompleteApproved(ctx context.Context, a store.QueuedAction,
	result ApprovedRun, cause error) (string, error) {
	verification := result.VerificationStatus
	if verification == "" {
		verification = "pending"
		if a.RollbackSQL != "" {
			verification = "monitoring"
		}
	}
	as := store.NewActionStore(e.controlDB())
	state := RunUncertainty(cause)
	var err error
	for _, seconds := range []int{0, 1, 5, 30, 60} {
		if seconds > 0 {
			select {
			case <-e.shutdownCh:
				return "", err
			case <-time.After(time.Duration(seconds) * time.Second):
			}
		}
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		err = as.CompleteChange(clean, a.ID, result.ActionLogID, verification, state, cause)
		cancel()
		if err == nil {
			return verification, nil
		}
		e.logFn("executor", "record change %d: %v", a.ID, err)
	}
	return "", fmt.Errorf("record change %d after retries: %w", a.ID, err)
}
