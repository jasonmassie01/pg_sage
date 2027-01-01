package notify

import (
	"testing"
	"time"
)

// Reverse the usual order. B has already entered the queue when the source
// returns A's stamped recovery. Quiet hours cannot stall B or reverse the
// channel's sequence. Neither failed transport can have its retry shortened.
func TestStampFinalLateClose(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		for _, mode := range []string{"due", "retry", "both_retried", "delivered"} {
			t.Run(store+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, store)
				f.clock.now = time.Date(2026, 12, 23, 21, 40, 0, 0, time.UTC)
				a := returnGuardOpening(t, f, true)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
				f.clock.Advance(21 * time.Minute)
				b := nextReturnEpisode(t, f, false)
				if b.Data["finding_created_at"] == a.Data["finding_created_at"] ||
					b.DedupKey != a.DedupKey {
					t.Fatal("expected two source stamps on one recipient key")
				}
				if mode == "delivered" {
					checkCompletedPage(t, f, a)
					return
				}
				checkOutstandingPage(t, f, a, mode)
			})
		}
	}
}

func checkCompletedPage(t *testing.T, f *subscriptionCatalog, a Event) {
	t.Helper()
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
	f.submit(t, currentReturnClose(a))
	f.clock.Advance(8*time.Hour + 59*time.Minute - time.Second)
	requireReturnDrain(t, f, DrainResult{}, 2)
	f.clock.Advance(time.Second)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 3)
	checkLateRecovery(t, f, a, 2)
}

func checkOutstandingPage(t *testing.T, f *subscriptionCatalog, a Event, mode string) {
	t.Helper()
	var page OutboxEntry
	due, calls := f.clock.Now(), 1
	if mode != "due" {
		page = claimReturnOpening(t, f)
		holdForTenMinutes(f)
		if got := f.d.attempt(t.Context(), page, due); got != "pending" {
			t.Fatalf("expected a critical retry, got %q", got)
		}
		due = due.Add(10 * time.Minute)
		calls++
		f.clock.Advance(2 * time.Minute)
	}
	f.submit(t, currentReturnClose(a))
	restartChannelClock(t, f)
	if mode != "due" {
		f.clock.Advance(due.Sub(f.clock.Now()) - time.Second)
		requireReturnDrain(t, f, DrainResult{}, calls)
		f.clock.Advance(time.Second)
	}
	if mode == "both_retried" {
		holdForTenMinutes(f)
		requireReturnDrain(t, f, DrainResult{Retried: 1}, calls+1)
		checkLateRecovery(t, f, a, calls)
		calls++
		requireNoJoinedDelivery(t, f, currentReturnClose(a))
		f.clock.Advance(10*time.Minute - time.Second)
		requireReturnDrain(t, f, DrainResult{}, calls)
		f.clock.Advance(time.Second)
	}
	requireReturnDrain(t, f, DrainResult{Sent: 1}, calls+1)
	checkLateRecovery(t, f, a, calls)
	checkWaitingPage(t, f, page, due, calls+1)
}

func checkLateRecovery(t *testing.T, f *subscriptionCatalog, a Event, position int) {
	t.Helper()
	got := f.sink.calls[position].Event
	if !got.Resolve || got.DedupKey != a.DedupKey ||
		got.Data["finding_created_at"] != a.Data["finding_created_at"] {
		t.Fatalf("expected the earlier warning's recovery, got %+v", got)
	}
}

func checkWaitingPage(t *testing.T, f *subscriptionCatalog, first OutboxEntry,
	due time.Time, calls int,
) {
	t.Helper()
	page := claimReturnOpening(t, f)
	if page.Event != "finding_opened" || !page.NextAttemptAt.Equal(due) ||
		first.ID != 0 && (page.ID != first.ID || page.Attempts != 1) {
		t.Fatalf("lost critical deadline or budget: row %d, %d attempts at %v",
			page.ID, page.Attempts, page.NextAttemptAt)
	}
	if got := f.d.attempt(t.Context(), page, f.clock.Now()); got != "sent" {
		t.Fatalf("critical after earlier close: %q", got)
	}
	if f.sink.callCount() != calls+1 || f.sink.calls[calls].Event.Resolve ||
		f.sink.calls[calls].Event.Severity != "critical" {
		t.Fatal("the next and only delivery must be the critical page")
	}
	f.clock.Advance(9 * time.Hour)
	requireReturnDrain(t, f, DrainResult{}, calls+1)
}

// Older upgrade openings have only a finding ID. A new retirement provides
// both fields. The supplied identity must match everything the route knew.
func TestStampFinalLegacyUpgrade(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		for _, mode := range []string{"same_id", "different_id", "different_stamp"} {
			t.Run(store+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, store)
				e, retired := joinUpgrade(t, f)
				if mode == "different_stamp" {
					retired.Data["finding_created_at"] = "2000-01-01T00:00:00Z"
				} else {
					delete(e.Data, "finding_created_at")
					if mode == "different_id" {
						retired.Data["finding_id"] = "9223372036854775807"
					}
				}
				f.submit(t, e)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
				if mode == "same_id" {
					resolveJoinUpgrade(t, f, e)
				}
				enableJoinChannel(t, f, false)
				for range 2 {
					submitQuietRetirement(t, f.d, retired)
				}
				open := mode != "same_id"
				ids := []int{f.sink.calls[0].Channel.ID}
				checkSecondRoutes(t, f, ids, e, open)
				enableJoinChannel(t, f, true)
				restartChannelClock(t, f)
				setReturnQuietRepeats(t, f, 0, 30)
				f.clock.Advance(30 * time.Minute)
				if open {
					requireReturnDrain(t, f, DrainResult{Reminders: 1, Sent: 1}, 2)
				} else {
					requireReturnDrain(t, f, DrainResult{}, 1)
					requireNoJoinedDelivery(t, f, retired)
				}
			})
		}
	}
}

// Worker 2 sees zero attempts while worker 1 is still in local capture.
// Only PostgreSQL reassigns the lease. Memory reuses its one sending row.
func TestStampFinalReminderReceipt(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		for _, mode := range []string{"retry", "sent", "failed"} {
			t.Run(store+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, store)
				setReturnRepeats(t, f)
				a := returnGuardOpening(t, f, false)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
				f.clock.Advance(5 * time.Minute)
				row := delayFirstReminder(t, f, store == "postgres", mode)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 3)
				restoreReturnEpisode(t, f, a)
				if mode != "retry" {
					checkReturnRows(t, f, row, mode, 1)
					checkReceiptMarker(t, f, row, 0)
					f.clock.Advance(11 * time.Minute)
					requireReturnDrain(t, f, DrainResult{}, 3)
					return
				}
				setReturnRepeats(t, f)
				resumeReturnGuard(t, f, a)
				checkReturnRows(t, f, row, "pending", 1)
				requireRetryAt(t, f, row, row.NextAttemptAt.Add(10*time.Minute), 3)
				requireReminderCapture(t, f, 3)
				requireNextReminder(t, f, 5*time.Minute, 4)
			})
		}
	}
}

func delayFirstReminder(t *testing.T, f *subscriptionCatalog,
	postgres bool, mode string,
) OutboxEntry {
	t.Helper()
	worker, start := f.d, f.clock.Now()
	if n, err := worker.queueReminders(t.Context(), start); err != nil || n != 1 {
		t.Fatalf("stage first reminder: %d, %v", n, err)
	}
	first := claimReturnOpening(t, f)
	sender := delayedReturnSender{mockSender: f.sink, pause: func() {
		worker.RegisterSender(f.sink)
		nextReturnEpisode(t, f, false)
		f.clock.Advance(outboxLease + time.Second)
		second := first
		if postgres {
			second = claimReturnOpening(t, f)
			if second.ID != first.ID || !second.claimedUntil.After(first.claimedUntil) {
				t.Fatal("next worker did not reclaim the same reminder")
			}
		}
		if second.Attempts != 0 || f.d.attempt(t.Context(), second, f.clock.Now()) != "cancelled" {
			t.Fatal("the new owner must cancel the unacknowledged reminder")
		}
		checkReturnRows(t, f, first, "cancelled", 1)
	}}
	want := mode
	switch mode {
	case "retry":
		want = "pending"
		sender.result = &HTTPStatusError{Code: 429, RetryAfter: 10 * time.Minute}
	case "failed":
		sender.result = ErrPermanent
	}
	worker.RegisterSender(sender)
	if got := worker.attempt(t.Context(), first, start); got != want {
		t.Fatalf("late reminder receipt returned %q, want %q", got, want)
	}
	if f.sink.callCount() != 2 || f.sink.calls[1].Event.Data["reminder"] != true {
		t.Fatal("only the original opening and first reminder should have reached transport")
	}
	return first
}
