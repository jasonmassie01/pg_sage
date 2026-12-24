package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/trigger"
)

type disabledFixture struct {
	rt       *databaseRuntime
	original *coordinator.View
	cancel   context.CancelFunc
	logs     *syncBuffer
}

func disabledReviewFixture(t *testing.T, tick time.Duration) disabledFixture {
	t.Helper()
	oldTick := reviewTriggerTick
	t.Cleanup(func() { reviewTriggerTick = oldTick })
	reviewTriggerTick = tick
	logs := captureLogs(t)
	ctx, cancel := context.WithCancel(t.Context())
	rt := reviewRuntime(t, ctx, "disabled_retry", true)
	t.Cleanup(func() { cancel(); rt.workers.Wait() })
	rt.cfg.Review.DeepReview.Enabled = true
	run := trigger.Run{Database: rt.spec.Name,
		Triggers: []trigger.Trigger{{Kind: trigger.KindCalendar}}}
	if _, err := rt.reviewTriggerReviewer().Review(ctx, run); err != nil {
		t.Fatal(err)
	}
	v, err := coordinator.Latest(ctx, rt.spec.Pool, rt.spec.Name)
	if err != nil || v == nil || v.State != "waiting_observation" || v.NextWake == nil {
		t.Fatalf("expected a live waiting observation before shutdown: %v", err)
	}
	rt.cfg.Review.Enabled = false
	return disabledFixture{rt: rt, cancel: cancel, original: v, logs: logs}
}

func (f disabledFixture) start(t *testing.T) <-chan struct{} {
	t.Helper()
	f.rt.startReviewTriggers()
	done := make(chan struct{})
	go func() { f.rt.workers.Wait(); close(done) }()
	err := trigger.Default.PreUpgrade(t.Context(), f.rt.spec.Name, 18, "pg_upgrade", time.Now())
	if !errors.Is(err, trigger.ErrUnknownDatabase) {
		t.Fatalf("disabled review registered a trigger queue: %v", err)
	}
	return done
}

func (f disabledFixture) blocked(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	ctx := t.Context()
	lock, err := f.rt.spec.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(ctx,
		"LOCK TABLE sage.review_investigation IN EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	done := f.start(t)
	eventually(t, 15*time.Second, "warning for the blocked startup cancellation", func() bool {
		return strings.Contains(f.logs.String(), "stop disabled reviews")
	})
	return done, func() {
		if err := lock.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func (f disabledFixture) drained(t *testing.T, done <-chan struct{}, cancelled bool) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("cancellation worker did not drain on success or shutdown")
	}
	v, err := coordinator.Latest(t.Context(), f.rt.spec.Pool, f.rt.spec.Name)
	if err != nil || v == nil || v.RunID != f.original.RunID ||
		v.RemainingCalls != f.original.RemainingCalls ||
		v.RemainingTokens != f.original.RemainingTokens {
		t.Fatalf("review was lost, replaced or spent budget during shutdown: %v", err)
	}
	if cancelled {
		if v.State != "cancelled" || v.Reason != "deep review disabled" ||
			v.Revision != f.original.Revision+1 || v.NextWake != nil {
			t.Fatalf("expected a single cancellation with no wake, got %q at revision %d",
				v.State, v.Revision)
		}
	} else if v.State != f.original.State || v.Revision != f.original.Revision ||
		v.NextWake == nil || !v.NextWake.Equal(*f.original.NextWake) {
		t.Fatalf("a stopped worker updated the investigation: %q at revision %d",
			v.State, v.Revision)
	}
}

func TestDisabledReviewRetryAfterStartupLock(t *testing.T) {
	f := disabledReviewFixture(t, 100*time.Millisecond)
	done, release := f.blocked(t)
	release()
	f.drained(t, done, true)
}

func TestDisabledReviewRetryStopsOnShutdown(t *testing.T) {
	f := disabledReviewFixture(t, time.Hour)
	done, release := f.blocked(t)
	select {
	case <-done:
		t.Error("the failed startup cancellation ended without waiting to retry")
	default:
	}
	f.cancel()
	release()
	f.drained(t, done, false)
}

func TestDisabledReviewRetryNoLoopAfterSuccess(t *testing.T) {
	f := disabledReviewFixture(t, time.Hour)
	f.rt.cfg.Review.DeepReview.Enabled = false
	f.drained(t, f.start(t), true)
	if strings.Contains(f.logs.String(), "stop disabled reviews") {
		t.Fatal("successful cancellation logged a warning")
	}
}
