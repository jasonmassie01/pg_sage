package notify

import (
	"errors"
	"testing"
	"time"
)

// Both openings use the same key, channel and queue clock. A sibling
// pending retry differs only by finding timestamp. It cannot remind for A.
func TestSubscriptionChannelReturnReminder(t *testing.T) {
	for _, kind := range []string{"memory", "postgres"} {
		modes := []string{"sibling", "sibling_lookup", "alone_lookup", "own_retry"}
		for _, mode := range modes {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, kind)
				a := returnGuardOpening(t, f, false)
				if mode == "own_retry" {
					checkOwnOpeningRetry(t, f)
					return
				}
				prior := 1
				if mode != "alone_lookup" {
					prior++
					nextReturnEpisode(t, f, false)
					holdSiblingRetry(t, f, a)
				}
				setReturnRepeats(t, f)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, prior)
				f.clock.Advance(5*time.Minute - time.Second)
				requireReturnDrain(t, f, DrainResult{}, prior)
				f.clock.Advance(time.Second)
				if mode == "sibling" {
					want := DrainResult{Sent: 1, Reminders: 1}
					requireReturnDrain(t, f, want, prior+1)
				} else {
					retryDueReminder(t, f, prior)
				}
				requireReminderCapture(t, f, prior)
			})
		}
	}
}

func setReturnRepeats(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	p, warns := NewAlertPolicy(5,
		map[string]int{"critical": 5, "warning": 0, "info": 0}, "", "", "UTC")
	if len(warns) > 0 {
		t.Fatalf("invalid reminder policy: %v", warns)
	}
	f.d.SetAlertPolicy(p)
}

func holdSiblingRetry(t *testing.T, f *subscriptionCatalog, a Event) {
	t.Helper()
	worker := f.d
	row := claimReturnOpening(t, f)
	worker.RegisterSender(delayedReturnSender{mockSender: f.sink,
		result: &HTTPStatusError{Code: 429, RetryAfter: 10 * time.Minute},
		pause:  func() { restoreReturnEpisode(t, f, a) },
	})
	if got := worker.attempt(t.Context(), row, f.clock.Now()); got != "pending" {
		t.Fatalf("sibling retry returned %q", got)
	}
	checkReturnRows(t, f, row, "pending", 1)
}

// Queue the reminder normally. Only channel lookup fails on the first
// attempt. The reminder must stay deliverable on its own retry clock.
func retryDueReminder(t *testing.T, f *subscriptionCatalog, prior int) {
	t.Helper()
	store := f.d.store
	f.d.store = returnLookupFailure{store, errors.New("temporary channel lookup")}
	got := f.drain(t)
	f.d.store = store
	if got != (DrainResult{Reminders: 1, Retried: 1}) || f.sink.callCount() != prior {
		t.Fatalf("failed reminder lookup was not retried: %+v, calls %d", got, f.sink.callCount())
	}
	f.clock.Advance(29 * time.Second)
	requireReturnDrain(t, f, DrainResult{}, prior)
	f.clock.Advance(time.Second)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, prior+1)
}

func requireReminderCapture(t *testing.T, f *subscriptionCatalog, prior int) {
	t.Helper()
	e := f.sink.calls[prior].Event
	if e.Data["reminder"] != true || e.Resolve || e.Severity != "critical" ||
		e.DedupKey != f.open().DedupKey {
		t.Fatalf("expected one current critical reminder, got %+v", e)
	}
	requireReturnDrain(t, f, DrainResult{}, prior+1)
}

func checkOwnOpeningRetry(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	setReturnRepeats(t, f)
	f.d.RegisterSender(delayedReturnSender{mockSender: f.sink,
		result: &HTTPStatusError{Code: 429, RetryAfter: 10 * time.Minute},
		pause:  func() { f.d.RegisterSender(f.sink) },
	})
	requireReturnDrain(t, f, DrainResult{Retried: 1}, 1)
	f.clock.Advance(5 * time.Minute)
	requireReturnDrain(t, f, DrainResult{}, 1)
	f.clock.Advance(5 * time.Minute)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
	if f.sink.calls[1].Event.Data["reminder"] == true {
		t.Fatal("retry became a reminder")
	}
	f.clock.Advance(5 * time.Minute)
	requireReturnDrain(t, f, DrainResult{Sent: 1, Reminders: 1}, 3)
	requireReminderCapture(t, f, 2)
}

func TestSubscriptionChannelReturnDueOrder(t *testing.T) {
	for _, kind := range []string{"memory", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			f := leaseCatalog(t, kind)
			a := returnGuardOpening(t, f, false)
			f.clock.Advance(24*time.Hour - 32*time.Second)
			nextReturnEpisode(t, f, false)
			worker := f.d
			b := claimReturnOpening(t, f)
			f.sink.failNext = true
			worker.RegisterSender(replaceDuringFailure{f.sink, func() {
				restoreReturnEpisode(t, f, a)
			}})
			if got := worker.attempt(t.Context(), b, f.clock.Now()); got != "pending" {
				t.Fatalf("sibling retry returned %q", got)
			}
			f.clock.Advance(31 * time.Second)
			first := claimReturnOpening(t, f)
			evt, err := decodeEvent(first.Payload)
			if err != nil || first.ID == b.ID ||
				evt.Data["finding_created_at"] != a.Data["finding_created_at"] {
				t.Fatalf("due earlier opening lost to a later sibling retry: %d, %v", first.ID, err)
			}
			if got := f.d.attempt(t.Context(), first, f.clock.Now()); got != "sent" {
				t.Fatalf("eligible earlier opening returned %q", got)
			}
			f.clock.Advance(2 * time.Second)
			requireReturnDrain(t, f, DrainResult{Cancelled: 1}, 2)
		})
	}
}
