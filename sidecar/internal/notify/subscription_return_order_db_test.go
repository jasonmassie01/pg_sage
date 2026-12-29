package notify

import (
	"testing"
	"time"
)

func TestSubscriptionChannelReturnOrder(t *testing.T) {
	for _, kind := range []string{"memory", "postgres"} {
		for _, mode := range []string{"closure", "terminal"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				f := newSubscriptionCatalog(t)
				if kind == "postgres" {
					durableSubscriptionClock(t, f)
				}
				f.clock.now = time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)
				restartChannelClock(t, f)
				if mode == "terminal" {
					checkDelayedTerminal(t, f, kind == "postgres")
					return
				}
				checkEarlierClosure(t, f)
			})
		}
	}
}

// A was queued before B, but its resumption must wait behind B's retrying
// closure. B's retry should not have to wait out A's 15-minute cooldown.
func checkEarlierClosure(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	a := returnGuardOpening(t, f, false)
	b := nextReturnEpisode(t, f, false)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
	f.change(t, finishWarning)
	f.submit(t, aliasClosure(b))
	f.sink.failNext = true
	requireReturnDrain(t, f, DrainResult{Retried: 1}, 2)
	restoreReturnEpisode(t, f, a)
	f.clock.Advance(29 * time.Second)
	requireReturnDrain(t, f, DrainResult{}, 2)
	f.clock.Advance(time.Second)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 3)
	close := f.sink.calls[2].Event
	if !close.Resolve || close.Data["finding_created_at"] != b.Data["finding_created_at"] {
		t.Fatalf("B must close before A can open: %+v", close)
	}
	f.clock.Advance(15*time.Minute - 31*time.Second)
	requireReturnDrain(t, f, DrainResult{}, 3)
	f.clock.Advance(time.Second)
	requireReturnOpening(t, f, a, 3)
}

// An interrupted transport may reject the opening permanently. A new
// source review must not turn that outcome into another delivery.
func checkDelayedTerminal(t *testing.T, f *subscriptionCatalog, postgres bool) {
	t.Helper()
	a := returnGuardOpening(t, f, false)
	first := claimReturnOpening(t, f)
	f.d.RegisterSender(delayedReturnSender{mockSender: f.sink, result: ErrPermanent, pause: func() {
		f.d.RegisterSender(f.sink)
		cancelOverlappingClaim(t, f, first, postgres)
	}})
	if got := f.d.attempt(t.Context(), first, f.clock.Now()); got != "failed" {
		t.Fatalf("permanent rejection returned %q", got)
	}
	checkReturnRows(t, f, first, "failed", 1)
	checkReceiptMarker(t, f, first, 0)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
	restoreReturnEpisode(t, f, a)
	requireReturnDrain(t, f, DrainResult{}, 2)
	f.clock.Advance(time.Hour)
	requireReturnDrain(t, f, DrainResult{}, 2)
	checkReturnRows(t, f, first, "failed", 1)
}
