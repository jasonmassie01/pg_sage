package notify

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Only channel lookup fails. The disconnected catalog, scheduler and
// durable outbox still take their normal paths. No external sends.
type returnLookupFailure struct {
	RuleStore
	cause error
}

func (s returnLookupFailure) Channel(context.Context, int) (*Channel, error) {
	return nil, s.cause
}

func failReturnLookup(t *testing.T, worker *Dispatcher, row OutboxEntry,
	batch time.Time, cause error) string {
	t.Helper()
	store := worker.store
	worker.store = returnLookupFailure{store, cause}
	defer func() { worker.store = store }()
	return worker.attempt(t.Context(), row, batch)
}

func leaseCatalog(t *testing.T, backend string) *subscriptionCatalog {
	t.Helper()
	f := newSubscriptionCatalog(t)
	if backend == "postgres" {
		durableSubscriptionClock(t, f)
	}
	f.clock.now = time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	restartChannelClock(t, f)
	return f
}

func TestSubscriptionChannelReturnLease(t *testing.T) {
	for _, backend := range []string{"postgres", "memory"} {
		for _, mode := range []string{"lookup", "transport", "receipt", "backoff"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, backend)
				switch mode {
				case "receipt":
					checkFirstClaimReceipt(t, f, backend == "postgres")
				case "backoff":
					checkBatchLookupTime(t, f)
				default:
					checkDueDuringBackoff(t, f, mode == "transport")
				}
			})
		}
	}
	// Only the durable store reclaims expired leases.
	for _, mode := range []string{"temporary", "permanent"} {
		t.Run("postgres/expired_"+mode, func(t *testing.T) {
			checkExpiredLookup(t, leaseCatalog(t, "postgres"), mode == "permanent")
		})
	}
}

// B started near the end of A's 24h lifetime. B's failed lookup or
// transport must not spend the last 15 seconds of A's eligibility.
func checkDueDuringBackoff(t *testing.T, f *subscriptionCatalog, transport bool) {
	t.Helper()
	a := returnGuardOpening(t, f, false)
	f.clock.Advance(24*time.Hour - 20*time.Second)
	b := nextReturnEpisode(t, f, false)
	worker, batch := f.d, f.clock.Now()
	row := claimReturnOpening(t, f)
	f.clock.Advance(5 * time.Second)
	want := 1
	if transport {
		want++
		f.sink.failNext = true
		worker.RegisterSender(replaceDuringFailure{f.sink, func() {
			restoreReturnEpisode(t, f, a)
		}})
		if got := worker.attempt(t.Context(), row, batch); got != "pending" {
			t.Fatalf("transient send error returned %q", got)
		}
	} else {
		restoreReturnEpisode(t, f, a)
		failReturnLookup(t, worker, row, batch, errors.New("temporary channel lookup"))
	}
	deadline := f.clock.Now().Add(30 * time.Second)
	f.clock.Advance(time.Second)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, want)
	checkReturnRows(t, f, row, "sent", 0)
	if !transport {
		checkReceiptMarker(t, f, row, 1)
		restoreReturnEpisode(t, f, b)
		requireRetryAt(t, f, row, deadline, want)
	}
}

// A channel can have many entries in one batch. A lookup that fails 20s
// into the batch still owes the whole 30s after the observed failure.
func checkBatchLookupTime(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	returnGuardOpening(t, f, false)
	row := claimReturnOpening(t, f)
	batch := f.clock.Now()
	f.clock.Advance(20 * time.Second)
	got := failReturnLookup(t, f.d, row, batch, errors.New("temporary channel lookup"))
	if got != "pending" {
		t.Fatalf("retryable lookup returned %q", got)
	}
	requireRetryAt(t, f, row, f.clock.Now().Add(30*time.Second), 0)
}

// W1 already delivered the initial opening when its first lease expired.
// W2 must notice the recorded receipt before it enters the sender.
func checkFirstClaimReceipt(t *testing.T, f *subscriptionCatalog, postgres bool) {
	t.Helper()
	returnGuardOpening(t, f, false)
	first := claimReturnOpening(t, f)
	second := first
	f.d.RegisterSender(delayedReturnSender{mockSender: f.sink, pause: func() {
		f.d.RegisterSender(f.sink)
		f.clock.Advance(outboxLease + time.Second)
		if postgres {
			second = claimReturnOpening(t, f)
			if second.ID != first.ID || !first.claimedUntil.Before(second.claimedUntil) {
				t.Fatal("the next worker did not reclaim the original opening")
			}
		}
		// Memory holds the original lease until the receipt is recorded.
	}})
	if got := f.d.attempt(t.Context(), first, f.clock.Now()); got != "sent" {
		t.Fatalf("first claim returned %q", got)
	}
	checkReturnRows(t, f, first, "sent", 1)
	if got := f.d.attempt(t.Context(), second, f.clock.Now()); got != "cancelled" {
		t.Errorf("a completed opening passed the final guard: %q", got)
	}
	requireReturnDrain(t, f, DrainResult{}, 1)
}

func checkExpiredLookup(t *testing.T, f *subscriptionCatalog, permanent bool) {
	t.Helper()
	returnGuardOpening(t, f, false)
	batch := f.clock.Now()
	first := claimReturnOpening(t, f)
	f.clock.Advance(outboxLease + time.Second)
	second := claimReturnOpening(t, f)
	if second.ID != first.ID || !first.claimedUntil.Before(second.claimedUntil) {
		t.Fatal("the next worker did not reclaim the original opening")
	}
	f.clock.Advance(time.Second)
	cause := errors.New("temporary channel lookup")
	if permanent {
		cause = ErrPermanent
	}
	failReturnLookup(t, f.d, first, batch, cause)
	checkReturnRows(t, f, first, "sending", 1)
	third, err := f.d.outbox.ClaimDue(t.Context(), f.clock.Now(), 1)
	if err != nil || len(third) != 0 {
		t.Fatalf("a third worker could claim the live lease: %d rows, %v", len(third), err)
	}
	if got := f.d.attempt(t.Context(), second, f.clock.Now()); got != "sent" {
		t.Fatalf("live lease returned %q", got)
	}
	checkReturnRows(t, f, first, "sent", 1)
	requireReturnDrain(t, f, DrainResult{}, 1)
}

func requireRetryAt(t *testing.T, f *subscriptionCatalog, original OutboxEntry,
	deadline time.Time, prior int) {
	t.Helper()
	f.clock.Advance(deadline.Sub(f.clock.Now()) - time.Second)
	requireReturnDrain(t, f, DrainResult{}, prior)
	f.clock.Advance(time.Second)
	retry := claimReturnOpening(t, f)
	if retry.ID != original.ID || !retry.NextAttemptAt.Equal(deadline) || retry.Attempts != 1 {
		t.Fatalf("retry entry %d at %s with %d attempts, want entry %d at %s with one attempt",
			retry.ID, retry.NextAttemptAt, retry.Attempts, original.ID, deadline)
	}
	old, err := decodeEvent(original.Payload)
	now, decodeErr := decodeEvent(retry.Payload)
	if err != nil || decodeErr != nil || old.Data["subscription_queued_at"] == nil ||
		old.Data["subscription_queued_at"] != now.Data["subscription_queued_at"] {
		t.Fatalf("the original eligibility window changed: %v %v", err, decodeErr)
	}
	if got := f.d.attempt(t.Context(), retry, f.clock.Now()); got != "sent" {
		t.Fatalf("verified retry returned %q", got)
	}
	checkReturnRows(t, f, original, "sent", 1)
	requireReturnDrain(t, f, DrainResult{}, prior+1)
}
