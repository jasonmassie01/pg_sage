package notify

import (
	"context"
	"testing"
	"time"
)

// The original sender is paused before recording its result. A subsequent
// send of the same opening has never passed the delivery guard.
func TestSubscriptionChannelReturnOverlap(t *testing.T) {
	for _, kind := range []string{"memory", "postgres"} {
		for _, mode := range []string{"queued", "claimed", "displaced", "withdrawn", "delayed_retry"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				f := newSubscriptionCatalog(t)
				if kind == "postgres" {
					durableSubscriptionClock(t, f)
				}
				f.clock.now = time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)
				restartChannelClock(t, f)
				if mode == "withdrawn" {
					withdrawBesideRetry(t, f)
					return
				}
				checkReceiptAfterReturn(t, f, mode, kind == "postgres")
			})
		}
	}
}

// Record the first local capture, install B, and let the worker detect the
// mismatch before the first sender records its acknowledgement or retry.
type delayedReturnSender struct {
	*mockSender
	pause  func()
	result error
}

func (s delayedReturnSender) Send(ctx context.Context, ch Channel, e Event) error {
	if err := s.mockSender.Send(ctx, ch, e); err != nil {
		return err
	}
	s.pause()
	return s.result
}

func checkReceiptAfterReturn(t *testing.T, f *subscriptionCatalog, mode string, postgres bool) {
	t.Helper()
	a := returnGuardOpening(t, f, false)
	first := claimReturnOpening(t, f)
	worker, start := f.d, f.clock.Now()
	var resumed OutboxEntry
	sender := delayedReturnSender{mockSender: f.sink, pause: func() {
		worker.RegisterSender(f.sink)
		cancelOverlappingClaim(t, f, first, postgres)
		if mode == "delayed_retry" {
			return
		}
		requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
		restoreReturnEpisode(t, f, a)
		checkReturnRows(t, f, OutboxEntry{DedupKey: a.DedupKey}, "pending", 1)
		switch mode {
		case "claimed":
			resumed = claimReturnOpening(t, f)
		case "displaced":
			// C must differ from both A and the acknowledged B.
			f.change(t, `UPDATE sage.findings SET created_at=created_at-interval '1 hour'
				WHERE object_identifier=$1`)
			nextReturnEpisode(t, f, false)
		}
	}}
	if mode == "delayed_retry" {
		sender.result = &HTTPStatusError{Code: 429, RetryAfter: 10 * time.Minute}
	}
	worker.RegisterSender(sender)
	got := worker.attempt(t.Context(), first, start)
	if mode == "delayed_retry" {
		if got != "pending" {
			t.Fatalf("expected a retryable response, got %q", got)
		}
		checkDelayedReturnRetry(t, f, a, start.Add(10*time.Minute))
		return
	}
	if got != "sent" {
		t.Fatalf("expected accepted original opening, got %q", got)
	}
	checkReturnRows(t, f, first, "sent", 1)
	checkReceiptMarker(t, f, first, 0)
	checkNoResend(t, f, a, resumed, mode)
}

func cancelOverlappingClaim(t *testing.T, f *subscriptionCatalog,
	first OutboxEntry, postgres bool) {
	t.Helper()
	nextReturnEpisode(t, f, false)
	f.clock.Advance(outboxLease + time.Second)
	// Only the PG store reclaims leases. Exercise the same cancellation
	// on memory's still-claimed entry while the real capture is pending.
	second := first
	if postgres {
		second = claimReturnOpening(t, f)
		if second.ID != first.ID || !second.claimedUntil.After(first.claimedUntil) {
			t.Fatal("replacement did not reclaim the original row")
		}
	}
	if got := f.d.attempt(t.Context(), second, f.clock.Now()); got != "cancelled" {
		t.Fatalf("replacement returned %q", got)
	}
	checkReturnRows(t, f, first, "cancelled", 1)
	checkReceiptMarker(t, f, first, 1)
}

func checkNoResend(t *testing.T, f *subscriptionCatalog, a Event, row OutboxEntry, mode string) {
	t.Helper()
	want := 2
	switch mode {
	case "claimed":
		if got := f.d.attempt(t.Context(), row, f.clock.Now()); got != "cancelled" {
			t.Errorf("a pre-send claim outlived its original acknowledgement: %q", got)
		}
	case "displaced":
		want++
		requireReturnDrain(t, f, DrainResult{Sent: 1}, want)
		restoreReturnEpisode(t, f, a)
	}
	requireReturnDrain(t, f, DrainResult{}, want)
	checkReturnRows(t, f, OutboxEntry{DedupKey: a.DedupKey}, "sent", want)
	restartChannelClock(t, f)
	resumeReturnGuard(t, f, a)
	requireReturnDrain(t, f, DrainResult{}, want)
}

func checkDelayedReturnRetry(t *testing.T, f *subscriptionCatalog, a Event, deadline time.Time) {
	t.Helper()
	restoreReturnEpisode(t, f, a)
	requireReturnDrain(t, f, DrainResult{}, 1)
	f.clock.Advance(deadline.Sub(f.clock.Now()) - time.Second)
	requireReturnDrain(t, f, DrainResult{}, 1)
	f.clock.Advance(time.Second)
	retry := claimReturnOpening(t, f)
	if retry.Attempts != 1 || !retry.NextAttemptAt.Equal(deadline) {
		t.Fatalf("return lost original attempt or deadline: %d at %s",
			retry.Attempts, retry.NextAttemptAt)
	}
	if got := f.d.attempt(t.Context(), retry, f.clock.Now()); got != "sent" {
		t.Fatalf("delivery at the retry deadline returned %q", got)
	}
	requireReturnDrain(t, f, DrainResult{}, 2)
}

func withdrawBesideRetry(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	critical := returnGuardOpening(t, f, false)
	first := claimReturnOpening(t, f)
	var warning Event
	f.sink.failNext = true
	f.d.RegisterSender(replaceDuringFailure{f.sink, func() {
		warning = nextReturnEpisode(t, f, true)
	}})
	if got := f.d.attempt(t.Context(), first, f.clock.Now()); got != "pending" {
		t.Fatalf("expected retryable first send, got %q", got)
	}
	f.d.RegisterSender(f.sink)
	checkReturnRows(t, f, OutboxEntry{DedupKey: critical.DedupKey}, "pending", 2)
	f.change(t, finishWarning)
	closure := aliasClosure(warning)
	closure.Severity = "warning"
	got, err := f.d.Submit(t.Context(), closure)
	if err != nil || got != (DispatchResult{Suppressed: 1}) {
		t.Fatalf("the deferred warning should close silently: %+v %v", got, err)
	}
	f.clock.Advance(time.Minute)
	restoreReturnEpisode(t, f, critical)
	requireReturnOpening(t, f, critical, 1)
}
