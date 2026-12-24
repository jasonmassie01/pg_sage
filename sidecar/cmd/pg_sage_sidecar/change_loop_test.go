package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type stalledChange struct {
	calls atomic.Int32
	began chan struct{}
}

func (s *stalledChange) RunCycle(ctx context.Context, replica bool) {
	if s.calls.Add(1) == 1 {
		close(s.began)
	}
	<-ctx.Done()
}

type retentionCount struct{ calls atomic.Int32 }

func (c *retentionCount) Run(context.Context) { c.calls.Add(1) }

// Database-specific runners are covered by the HA and retention suites.
// No SQL or configuration is accepted by the loop.
func TestOrchestratorDoesNotWaitForDDL(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m, _ := scriptedHAMonitor(false)
	ex := &stalledChange{began: make(chan struct{})}
	clean := &retentionCount{}
	plan := &countingPlans{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fleetDBOrchestrator(ctx, fleetCycleDeps{name: "stalled", ha: m, exec: ex, plans: plan,
			cleaner: clean, interval: 20 * time.Millisecond})
	}()
	select {
	case <-ex.began:
	case <-time.After(time.Second):
		t.Fatal("no change started")
	}
	due := time.Now().Add(time.Second)
	for time.Now().Before(due) && (plan.ticks.Load() < 2 || clean.calls.Load() < 2) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdown left a worker running")
	}
	if ex.calls.Load() != 1 || plan.ticks.Load() < 2 || clean.calls.Load() < 2 {
		t.Fatalf("changes=%d plans=%d retention=%d", ex.calls.Load(), plan.ticks.Load(), clean.calls.Load())
	}
}
