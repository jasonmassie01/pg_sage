package analyzer

import (
	"context"
	"errors"
)

// CheckAgain sends a request to the normal event loop. It must not call the
// analyzer in parallel with a scheduled cycle or use the HTTP request lifetime.
func (a *Analyzer) CheckAgain(ctx context.Context) error {
	if a == nil || a.checkAgain == nil {
		return errors.New("analysis is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	select {
	case a.checkAgain <- done:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Collect again even if a cached snapshot is available. Otherwise a catalog
// edit just after startup cannot be seen until the scheduled collection.
func (a *Analyzer) recheck(ctx context.Context) error {
	if err := a.collector.CheckAgain(ctx); err != nil {
		return err
	}
	if err := a.trackedCycle(ctx); err != nil {
		return err
	}
	a.signalReview()
	return nil
}

// ReviewReady wakes a waiting Ask review after the initial analysis or
// an operator recheck. Routine cycles keep their own cadence.
func (a *Analyzer) ReviewReady() <-chan struct{} { return a.reviewReady }

func (a *Analyzer) signalReview() {
	select {
	case a.reviewReady <- struct{}{}:
	default:
	}
}
