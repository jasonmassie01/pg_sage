package notify

import (
	"testing"
	"time"
)

// All clocks belong to the scheduler. The catalog and control stores are
// unchanged between the first accepted opening and ordinary source replay.
func TestSubscriptionChannelReturnRepeatClock(t *testing.T) {
	for _, kind := range []string{"postgres", "memory"} {
		for _, mode := range []string{"sent", "retry"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, kind)
				setReturnRepeats(t, f)
				a := returnGuardOpening(t, f, false)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
				f.clock.Advance(5 * time.Minute)
				first := attemptFirstReminder(t, f, mode == "retry")
				nextReturnEpisode(t, f, false)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 3)
				f.clock.Advance(30 * time.Second)
				replayOriginalNotice(t, f, a)
				setReturnRepeats(t, f)
				requireReturnDrain(t, f, DrainResult{}, 3)
				if mode == "sent" {
					requireNextReminder(t, f, 4*time.Minute+30*time.Second, 3)
					return
				}
				deadline := first.NextAttemptAt.Add(10 * time.Minute)
				requireRetryAt(t, f, first, deadline, 3)
				requireReminderCapture(t, f, 3)
				requireNextReminder(t, f, 5*time.Minute, 4)
			})
		}
	}
}

func attemptFirstReminder(t *testing.T, f *subscriptionCatalog, retry bool) OutboxEntry {
	t.Helper()
	n, err := f.d.queueReminders(t.Context(), f.clock.Now())
	if err != nil || n != 1 {
		t.Fatalf("first reminder was not scheduled: %d, %v", n, err)
	}
	row := claimReturnOpening(t, f)
	want := "sent"
	if retry {
		want = "pending"
		holdForTenMinutes(f)
	}
	if got := f.d.attempt(t.Context(), row, f.clock.Now()); got != want {
		t.Fatalf("first reminder returned %q, want %q", got, want)
	}
	if f.sink.callCount() != 2 || f.sink.calls[1].Event.Data["reminder"] != true {
		t.Fatal("expected the first reminder after the accepted opening")
	}
	checkReturnRows(t, f, row, want, 1)
	return row
}

func holdForTenMinutes(f *subscriptionCatalog) {
	f.d.RegisterSender(delayedReturnSender{mockSender: f.sink,
		result: &HTTPStatusError{Code: 429, RetryAfter: 10 * time.Minute},
		pause:  func() { f.d.RegisterSender(f.sink) },
	})
}

func requireNextReminder(t *testing.T, f *subscriptionCatalog, delay time.Duration, calls int) {
	t.Helper()
	f.clock.Advance(delay - time.Second)
	requireReturnDrain(t, f, DrainResult{}, calls)
	f.clock.Advance(time.Second)
	requireReturnDrain(t, f, DrainResult{Reminders: 1, Sent: 1}, calls+1)
	requireReminderCapture(t, f, calls)
}

func setReturnQuietRepeats(t *testing.T, f *subscriptionCatalog, critical, warning int) {
	t.Helper()
	p, warns := NewAlertPolicy(5, map[string]int{
		"critical": critical, "warning": warning, "info": 0,
	}, "22:00", "07:00", "UTC")
	if len(warns) != 0 {
		t.Fatalf("invalid fixture policy: %v", warns)
	}
	f.d.SetAlertPolicy(p)
}

func currentReturnClose(e Event) Event {
	category, _ := e.Data["category"].(string)
	object, _ := e.Data["object"].(string)
	close := FindingResolvedEvent("cleared", "orders", category, object, e.Severity)
	for _, field := range []string{"finding_id", "finding_created_at"} {
		if stamp, ok := e.Data[field]; ok {
			close.Data[field] = stamp
		}
	}
	return close
}

// A due critical reminder can advance a waiting quiet closure. A transport
// retry on that closure must still keep its own backoff. In both cases the
// close must precede the reminder, including when A already has a receipt.
func TestSubscriptionChannelReturnRepeatOrder(t *testing.T) {
	for _, kind := range []string{"postgres", "memory"} {
		for _, mode := range []string{"quiet", "retry"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, kind)
				f.clock.now = time.Date(2026, 12, 23, 21, 35, 0, 0, time.UTC)
				setReturnQuietRepeats(t, f, 30, 0)
				a := returnGuardOpening(t, f, false)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
				f.clock.Advance(5 * time.Minute)
				b := nextReturnEpisode(t, f, true)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
				holdPriorClose(t, f, b, mode == "retry")
				f.change(t, `UPDATE sage.findings SET status='open',resolved_at=NULL
					WHERE object_identifier=$1`)
				replayOriginalNotice(t, f, a)
				setReturnQuietRepeats(t, f, 30, 0)
				first := DrainResult{Reminders: 1, Sent: 1}
				prior := 2
				if mode == "retry" {
					prior++
					requireReturnDrain(t, f, DrainResult{Reminders: 1}, prior)
					f.clock.Advance(3*time.Minute - time.Second)
					requireReturnDrain(t, f, DrainResult{}, prior)
					f.clock.Advance(time.Second)
					first.Reminders = 0
				}
				requireReturnDrain(t, f, first, prior+1)
				close := f.sink.calls[prior].Event
				if !close.Resolve || close.Data["finding_created_at"] != b.Data["finding_created_at"] {
					t.Fatalf("the earlier closure should be first: %+v", close)
				}
				requireReturnDrain(t, f, DrainResult{Sent: 1}, prior+2)
				requireReminderCapture(t, f, prior+1)
			})
		}
	}
}

func holdPriorClose(t *testing.T, f *subscriptionCatalog, b Event, retry bool) {
	t.Helper()
	f.change(t, finishWarning)
	if retry {
		f.clock.Advance(19 * time.Minute) // 21:59, before quiet hours.
		f.submit(t, currentReturnClose(b))
		holdForTenMinutes(f)
		requireReturnDrain(t, f, DrainResult{Retried: 1}, 3)
		f.clock.Advance(7 * time.Minute)
	} else {
		f.clock.Advance(21 * time.Minute) // 22:01, wait for 07:00.
		f.submit(t, currentReturnClose(b))
		requireReturnDrain(t, f, DrainResult{}, 2)
		f.clock.Advance(5 * time.Minute)
	}
}
