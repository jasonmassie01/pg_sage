//go:build integration

package workload

import (
	"context"
	"time"
)

// Discovery reads the two latest completed UTC hours. Allow 30 seconds for
// measuring both batches and starting discovery before anchoring the fixture.
func rollupDelay(now time.Time) time.Duration {
	next := now.UTC().Truncate(time.Hour).Add(time.Hour)
	if remaining := next.Sub(now); remaining <= 30*time.Second {
		return remaining + time.Second
	}
	return 0
}

func rollupHour(ctx context.Context) (time.Time, error) {
	now := time.Now().UTC()
	if delay := rollupDelay(now); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		case <-timer.C:
			now = time.Now().UTC()
		}
	}
	return now.Truncate(time.Hour), nil
}
