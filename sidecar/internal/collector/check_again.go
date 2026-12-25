package collector

import (
	"context"
	"errors"
)

// CheckAgain requests a fresh sample on the normal collector goroutine.
// Never bypass the breaker, write two snapshots in parallel or hold up
// the loop if the caller has stopped waiting.
func (c *Collector) CheckAgain(ctx context.Context) error {
	if c == nil || c.checkAgain == nil {
		return errors.New("collection is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	select {
	case c.checkAgain <- done:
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
