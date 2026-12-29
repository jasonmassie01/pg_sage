package notify

import (
	"testing"
	"time"
)

// Only the durable store reassigns leases. Worker 1 passed the guard before
// its local send failed. By the time it writes that retry, worker 2 is live.
func TestSubscriptionChannelReturnTransportLease(t *testing.T) {
	f := leaseCatalog(t, "postgres")
	returnGuardOpening(t, f, false)
	first := claimReturnOpening(t, f)
	var live OutboxEntry
	f.sink.failNext = true
	f.d.RegisterSender(replaceDuringFailure{f.sink, func() {
		f.d.RegisterSender(f.sink)
		f.clock.Advance(outboxLease + time.Second)
		live = claimReturnOpening(t, f)
		if live.ID != first.ID || !live.claimedUntil.After(first.claimedUntil) {
			t.Fatal("second worker must reclaim the same opening under a new lease")
		}
		f.clock.Advance(time.Second)
	}})
	f.d.attempt(t.Context(), first, f.clock.Now())
	if f.sink.callCount() != 1 {
		t.Fatalf("the first attempt must reach local capture once, got %d", f.sink.callCount())
	}
	checkReturnRows(t, f, live, "sending", 1)
	third, err := f.d.outbox.ClaimDue(t.Context(), f.clock.Now(), 1)
	if err != nil || len(third) != 0 {
		t.Fatalf("obsolete retry exposed a third lease: %d rows, %v", len(third), err)
	}
	if got := f.d.attempt(t.Context(), live, f.clock.Now()); got != "sent" {
		t.Fatalf("live worker lost its delivery: %q", got)
	}
	checkReturnRows(t, f, live, "sent", 1)
	f.clock.Advance(time.Hour)
	requireReturnDrain(t, f, DrainResult{}, 2)
}
