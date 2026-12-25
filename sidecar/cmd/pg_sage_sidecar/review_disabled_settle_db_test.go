package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/trigger"
)

// With Deep Review disabled, a startup settle that times out (here: the
// investigation table is locked) is logged, and the leader's trigger tick
// settles the pending investigation once the lock is gone.
func TestDisabledDeepReviewSettleLogsTimeoutAndRetriesOnTick(t *testing.T) {
	logs := captureLogs(t)
	oldFirst, oldTick := reviewTriggerFirst, reviewTriggerTick
	t.Cleanup(func() { reviewTriggerFirst, reviewTriggerTick = oldFirst, oldTick })
	ctx, cancel := context.WithCancel(context.Background())
	rt := reviewRuntime(t, ctx, "deep_settle", true)
	t.Cleanup(func() { cancel(); rt.workers.Wait() })
	rt.cfg.Review.DeepReview.Enabled = true
	run := trigger.Run{Database: rt.spec.Name,
		Triggers: []trigger.Trigger{{Kind: trigger.KindCalendar}}}
	if _, err := rt.reviewTriggerReviewer().Review(ctx, run); err != nil {
		t.Fatal(err)
	}
	rt.cfg.Review.DeepReview.Enabled = false
	lock, err := rt.spec.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(context.Background()) }()
	if _, err = lock.Exec(ctx,
		"LOCK TABLE sage.review_investigation IN EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	reviewTriggerFirst, reviewTriggerTick = 8*time.Second, 250*time.Millisecond
	rt.startReviewTriggers()
	eventually(t, 15*time.Second, "a WARN for the timed-out settle", func() bool {
		return strings.Contains(logs.String(), "stop disabled reviews")
	})
	if err = lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, 30*time.Second, "the investigation cancelled on a tick", func() bool {
		v, err := coordinator.Latest(ctx, rt.spec.Pool, run.Database)
		return err == nil && v != nil && v.State == "cancelled"
	})
}
