package notify

import (
	"errors"
	"testing"
	"time"
)

// A's old recovery arrives while B's attempt is in flight. The channel
// must wait for B's actual outcome before advancing a quiet recovery.
func TestCombinedRecipientLeasedPage(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		for _, mode := range []string{"hold", "lookup", "retry", "both_retried", "sent"} {
			t.Run(store+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, store)
				f.clock.now = time.Date(2026, 12, 23, 21, 40, 0, 0, time.UTC)
				a := returnGuardOpening(t, f, true)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
				f.clock.Advance(21 * time.Minute)
				nextReturnEpisode(t, f, false)
				b := claimReturnOpening(t, f)
				f.submit(t, currentReturnClose(a))
				requireReturnDrain(t, f, DrainResult{}, 1)
				if mode == "sent" {
					checkCompletedLease(t, f, a, b)
					return
				}
				checkReturnedLease(t, f, a, b, mode)
			})
		}
	}
}

func checkCompletedLease(t *testing.T, f *subscriptionCatalog, a Event, b OutboxEntry) {
	t.Helper()
	if got := f.d.attempt(t.Context(), b, f.clock.Now()); got != "sent" {
		t.Fatalf("critical delivery returned %q", got)
	}
	restartChannelClock(t, f)
	f.clock.Advance(8*time.Hour + 59*time.Minute - time.Second)
	requireReturnDrain(t, f, DrainResult{}, 2)
	f.clock.Advance(time.Second)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 3)
	checkLateRecovery(t, f, a, 2)
}

func returnLeasedPage(t *testing.T, f *subscriptionCatalog, row OutboxEntry,
	mode string,
) (time.Time, int) {
	t.Helper()
	start := f.clock.Now()
	delay, calls := 30*time.Second, 1
	var result string
	switch mode {
	case "hold":
		f.change(t, `UPDATE sage.findings SET detail=detail || '{"evidence_pending":true}'::jsonb
			WHERE object_identifier=$1`)
		result = f.d.attempt(t.Context(), row, start)
		f.change(t, `UPDATE sage.findings SET detail=detail-'evidence_pending',
			last_seen=clock_timestamp() WHERE object_identifier=$1`)
	case "lookup":
		result = failReturnLookup(t, f.d, row, start, errors.New("temporary channel lookup"))
	default:
		holdForTenMinutes(f)
		delay, calls = 10*time.Minute, 2
		result = f.d.attempt(t.Context(), row, start)
	}
	if result != "pending" || f.sink.callCount() != calls {
		t.Fatalf("critical returned %q with %d calls, want pending and %d",
			result, f.sink.callCount(), calls)
	}
	checkReturnRows(t, f, row, "pending", 1)
	return start.Add(delay), calls
}

func checkReturnedLease(t *testing.T, f *subscriptionCatalog, a Event, b OutboxEntry,
	mode string,
) {
	t.Helper()
	due, calls := returnLeasedPage(t, f, b, mode)
	restartChannelClock(t, f)
	f.clock.Advance(due.Sub(f.clock.Now()) - time.Second)
	requireReturnDrain(t, f, DrainResult{}, calls)
	f.clock.Advance(time.Second)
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
	if mode != "hold" {
		checkWaitingPage(t, f, b, due, calls+1)
		return
	}
	page := claimReturnOpening(t, f)
	if page.ID != b.ID || page.Attempts != 0 || !page.NextAttemptAt.Equal(due) {
		t.Fatalf("evidence hold changed the row, budget or release: %d, %d, %v",
			page.ID, page.Attempts, page.NextAttemptAt)
	}
	if got := f.d.attempt(t.Context(), page, f.clock.Now()); got != "sent" ||
		f.sink.callCount() != calls+2 || f.sink.calls[calls+1].Event.Severity != "critical" {
		t.Fatalf("expected the held critical page after the older recovery, got %q", got)
	}
	f.clock.Advance(9 * time.Hour)
	requireReturnDrain(t, f, DrainResult{}, calls+2)
}

// Only identity retirement may stop an unidentifiable legacy upgrade
// warning on a disabled channel. Its receipt cannot prove a stamped match.
func TestCombinedRecipientLegacyRetirement(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		for _, mode := range []string{"retire", "ordinary"} {
			t.Run(store+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, store)
				e, close := joinUpgrade(t, f)
				if mode == "ordinary" {
					close = currentReturnClose(e)
				}
				delete(e.Data, "finding_created_at")
				delete(e.Data, "finding_id")
				f.submit(t, e)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
				resolveJoinUpgrade(t, f, close)
				enableJoinChannel(t, f, false)
				for range 2 {
					submitQuietRetirement(t, f.d, close)
				}
				key := OutboxEntry{DedupKey: e.DedupKey}
				checkReturnRows(t, f, key, "cancelled", 0)
				checkReturnRows(t, f, key, "pending", 0)
				checkSecondRoutes(t, f, []int{f.sink.calls[0].Channel.ID}, e, mode == "ordinary")
				enableJoinChannel(t, f, true)
				restartChannelClock(t, f)
				setReturnQuietRepeats(t, f, 0, 30)
				f.clock.Advance(30 * time.Minute)
				if mode == "ordinary" {
					requireReturnDrain(t, f, DrainResult{Reminders: 1, Sent: 1}, 2)
					return
				}
				requireNoJoinedDelivery(t, f, close)
				requireReturnDrain(t, f, DrainResult{}, 1)
			})
		}
	}
}
