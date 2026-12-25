package collector

import (
	"context"
	"errors"

	"github.com/pg-sage/sidecar/internal/selfbudget"
)

// ErrCycleSkipped is a cycle the circuit breaker skipped (load too high,
// or the load query failed): it collected nothing.
var ErrCycleSkipped = errors.New("collector cycle skipped")

// trackedCycle runs a cycle as one run of the collector loop on the
// database ctx carries: its busy time for the self-budget, LLM waits and
// nested runs excluded (footprint-07), and, when it stored no snapshot, a
// failed run (observability-06). Requested checks receive that same result.
func (c *Collector) trackedCycle(ctx context.Context, ticker intervalResetter) error {
	ctx, done := c.loopTracker().TrackForErr(ctx, "collector")
	err := c.cycle(ctx, ticker)
	done(err)
	return err
}

// loopTracker is the process-wide loop tracker unless a test replaced it.
func (c *Collector) loopTracker() *selfbudget.Loops {
	if c.loops != nil {
		return c.loops
	}
	return selfbudget.Process()
}
