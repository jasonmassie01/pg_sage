package sre

import (
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// sre-06 review: a plan step heartbeats its lease once, then runs its
// probes, and each probe may now wait for its slots twice (retryQueued).
// A step of four probes can therefore outlast the lease TTL; the step
// must hold its lease while its probes run, or its commit is refused as
// a stale worker's and the investigation loses its claim.
// No concurrency test beyond the heartbeat goroutine itself: the step's
// probes run in order.

func TestCollect_SlowRetriedStepOutlastingTheLeaseTTLStillCommits(t *testing.T) {
	limits := DefaultLimits()
	limits.LeaseTTL = 6 * time.Second
	st, _, ctx := liveStore(t, limits)
	runner := idleChainRunner()
	graph := runner.scripts[probes.LockGraph][0]
	runner.script(probes.LockGraph, queueRefusal(probes.LockGraph), graph)
	// PostgreSQL expires leases on wall time while Go timers use monotonic
	// time. A two-second clock correction can exhaust a two-second lease
	// between ticks. Use the model-turn margin and keep five calls at 1.5
	// leases total, so an initial heartbeat alone still cannot suffice.
	runner.hook = func(probes.ID, int) { time.Sleep(limits.LeaseTTL * 3 / 10) }
	c, _ := testCoordinator(t, ctx, st, runner, nil)
	started := time.Now()
	inv := startAndRun(t, ctx, c, lockTrigger("slow-step"))
	finished := time.Now()
	t.Logf("elapsed monotonic %v, wall %v, lease %v", finished.Sub(started),
		finished.Round(0).Sub(started.Round(0)), limits.LeaseTTL)
	if inv.State != StateConcluded || inv.Summary.Root != "idle_in_tx_holder" ||
		inv.ProbeCount != 4 {
		t.Fatalf("investigation = %s root %q with %d probes, want concluded "+
			"idle_in_tx_holder from 4", inv.State, inv.Summary.Root, inv.ProbeCount)
	}
	if runner.total() != 5 {
		t.Fatalf("probe runs = %d, want 5 (4 plus one retry)", runner.total())
	}
	if claims := payloads(t, st, inv, EventClaimed); len(claims) != 1 {
		t.Fatalf("claimed %d times, want one uninterrupted lease", len(claims))
	}
	if err := st.VerifyEvents(ctx, inv.Scope, inv.ID); err != nil {
		t.Fatalf("event chain: %v", err)
	}
}

func TestRunStepHeld_LostLeaseIsReturnedAndStopsTheStep(t *testing.T) {
	limits := DefaultLimits()
	limits.LeaseTTL = time.Second
	st, _, ctx := liveStore(t, limits)
	runner := idleChainRunner()
	c, _ := testCoordinator(t, ctx, st, runner, nil)
	inv, _, err := c.Start(ctx, lockTrigger("lost-step"))
	if err != nil {
		t.Fatal(err)
	}
	lease, err := st.Claim(ctx, inv.Scope, inv.ID, c.worker)
	if err != nil {
		t.Fatal(err)
	}
	// Another worker's fence: every heartbeat of this lease is refused.
	stale := lease
	stale.Fence++
	runner.hook = func(probes.ID, int) { time.Sleep(700 * time.Millisecond) }
	plan, _ := planFor(TriggerLock, time.Hour)
	results, _, err := c.runStepHeld(ctx, stale, plan[0])
	if !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("runStepHeld on a lost lease: err = %v, want ErrLeaseLost", err)
	}
	if len(results) != len(plan[0].calls) {
		t.Fatalf("results = %d, want one per call (%d)", len(results), len(plan[0].calls))
	}
}
