package notify

import (
	"context"
	"testing"
	"time"
)

// Keep a real disconnected catalog entry and the original control store.
// Model a colliding cluster by changing just the finding creation instant,
// or use a different owned database for a genuinely absent subscriber.
func TestSubscriptionChannelReturnGuard(t *testing.T) {
	modes := []string{"empty", "claimed", "quiet_warning", "acknowledging", "retry", "expires"}
	for _, backend := range []string{"memory", "postgres"} {
		for _, mode := range modes {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				f := newSubscriptionCatalog(t)
				if backend == "postgres" {
					durableSubscriptionClock(t, f)
				}
				f.clock.now = time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
				restartChannelClock(t, f)
				first := returnGuardOpening(t, f, mode == "quiet_warning")
				displaceBeforeReturn(t, f, first, mode)
				restartChannelClock(t, f)
				resumeReturnGuard(t, f, first)
				switch mode {
				case "expires":
					f.clock.Advance(time.Second)
					requireReturnDrain(t, f, DrainResult{Cancelled: 1}, 1)
					resumeReturnGuard(t, f, first)
					requireReturnDrain(t, f, DrainResult{}, 1)
				case "acknowledging":
					requireReturnDrain(t, f, DrainResult{}, 2)
				case "quiet_warning":
					f.clock.Advance(6*time.Hour - time.Second)
					requireReturnDrain(t, f, DrainResult{}, 0)
					f.clock.Advance(time.Second)
					requireReturnOpening(t, f, first, 0)
				case "retry":
					requireReturnRetry(t, f, first)
				case "claimed":
					requireReturnOpening(t, f, first, 1)
				case "empty":
					requireReturnOpening(t, f, first, 0)
				}
			})
		}
	}
}

// Use the same synthetic severity as the quiet-hour tests. No worker or
// publisher is enabled. The scheduler and both outbox stores are real.
func returnGuardOpening(t *testing.T, f *subscriptionCatalog, warning bool) Event {
	t.Helper()
	e := f.open()
	if warning {
		f.change(t, `UPDATE sage.findings SET severity='warning',title='rising errors'
			WHERE object_identifier=$1`)
		e = FindingOpenedEvent("rising errors", "", "orders", "subscription_errors", f.key, "warning")
	}
	identifySubscriptionEpisode(t, f, e)
	f.submit(t, e)
	return e
}

func displaceBeforeReturn(t *testing.T, f *subscriptionCatalog, first Event, mode string) {
	t.Helper()
	if mode == "empty" {
		f.bind(t.Context(), "orders", defaultRuleDB(t))
		requireReturnDrain(t, f, DrainResult{Cancelled: 1}, 0)
		return
	}
	if mode == "retry" {
		f.sink.failNext = true
		requireReturnDrain(t, f, DrainResult{Retried: 1}, 1)
	}
	replace := func() {
		f.change(t, `UPDATE sage.findings SET created_at=created_at-interval '1 hour'
			WHERE object_identifier=$1`)
		other := returnGuardOpening(t, f, first.Severity == "warning")
		if other.Data["finding_created_at"] == first.Data["finding_created_at"] {
			t.Fatal("replacement shares the original stamp")
		}
	}
	if mode == "claimed" || mode == "acknowledging" {
		switchDuringReturnClaim(t, f, replace, mode == "acknowledging")
	} else {
		replace()
	}
	if mode == "quiet_warning" {
		requireReturnDrain(t, f, DrainResult{}, 0)
	} else {
		want := 1
		if mode == "retry" || mode == "acknowledging" {
			want = 2
		}
		requireReturnDrain(t, f, DrainResult{Sent: 1}, want)
	}
	f.change(t, `UPDATE sage.findings SET created_at=created_at+interval '1 hour'
		WHERE object_identifier=$1`)
	if mode == "expires" {
		f.clock.Advance(24*time.Hour - time.Second)
	}
}

type replaceAfterCapture struct {
	*mockSender
	replace func()
}

func (s replaceAfterCapture) Send(ctx context.Context, ch Channel, e Event) error {
	if err := s.mockSender.Send(ctx, ch, e); err != nil {
		return err
	}
	s.replace()
	return nil
}

// Execute the same attempt as the worker with an explicit pause either
// before its source read or after the sink accepted A but before FinishAttempt.
func switchDuringReturnClaim(t *testing.T, f *subscriptionCatalog, replace func(), accepted bool) {
	t.Helper()
	now := f.clock.Now()
	rows, err := f.d.outbox.ClaimDue(t.Context(), now, 1)
	if err != nil || len(rows) != 1 || rows[0].Status != "sending" {
		t.Fatalf("claim opening: got %d rows, %v", len(rows), err)
	}
	want, calls := "cancelled", 0
	if accepted {
		f.d.RegisterSender(replaceAfterCapture{f.sink, replace})
		want, calls = "sent", 1
	} else {
		replace()
	}
	status := f.d.attempt(t.Context(), rows[0], now)
	f.d.RegisterSender(f.sink)
	if status != want || f.sink.callCount() != calls {
		t.Fatalf("claimed A returned %q, calls %d, want %q and %d",
			status, f.sink.callCount(), want, calls)
	}
}

func resumeReturnGuard(t *testing.T, f *subscriptionCatalog, first Event) {
	t.Helper()
	check := f.open()
	check.Severity = first.Severity
	identifySubscriptionEpisode(t, f, check)
	if check.Data["finding_id"] != first.Data["finding_id"] ||
		check.Data["finding_created_at"] != first.Data["finding_created_at"] {
		t.Fatal("return must use the same original finding")
	}
	current := map[string][]string{"subscription_errors": {f.key}}
	if err := f.d.ResumeSubscriptionOpenings(t.Context(), "orders", f.db, current); err != nil {
		t.Fatalf("relay the verified original finding: %v", err)
	}
}

func requireReturnDrain(t *testing.T, f *subscriptionCatalog, want DrainResult, calls int) {
	t.Helper()
	if got := f.drain(t); got != want || f.sink.callCount() != calls {
		t.Fatalf("drain %+v, calls %d, want %+v and %d", got, f.sink.callCount(), want, calls)
	}
}

func requireReturnOpening(t *testing.T, f *subscriptionCatalog, first Event, prior int) {
	t.Helper()
	requireReturnDrain(t, f, DrainResult{Sent: 1}, prior+1)
	call := f.sink.calls[prior]
	if call.Event.Resolve || call.Event.Severity != first.Severity ||
		call.Event.DedupKey != first.DedupKey || call.Event.Data["reminder"] == true ||
		(prior > 0 && call.Channel.ID != f.sink.calls[0].Channel.ID) {
		t.Fatalf("wrong opening after return: %+v", call)
	}
	restartChannelClock(t, f)
	resumeReturnGuard(t, f, first)
	requireReturnDrain(t, f, DrainResult{}, prior+1)
	f.change(t, finishWarning)
	close := aliasClosure(first)
	close.Severity = first.Severity
	f.submit(t, close)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, prior+2)
	last := f.sink.calls[prior+1]
	if !last.Event.Resolve || last.Channel.ID != call.Channel.ID ||
		last.Event.Data["finding_created_at"] != first.Data["finding_created_at"] {
		t.Fatalf("wrong closure after return: %+v", last)
	}
}

func requireReturnRetry(t *testing.T, f *subscriptionCatalog, first Event) {
	t.Helper()
	// The failed first transport's 30s deadline must survive failback.
	f.clock.Advance(29 * time.Second)
	requireReturnDrain(t, f, DrainResult{}, 2)
	f.clock.Advance(time.Second)
	f.sink.failNext = true
	requireReturnDrain(t, f, DrainResult{Retried: 1}, 3)
	// A second failure waits 60s. Restarting at attempt zero sends early.
	f.clock.Advance(59 * time.Second)
	requireReturnDrain(t, f, DrainResult{}, 3)
	f.clock.Advance(time.Second)
	requireReturnOpening(t, f, first, 3)
}
