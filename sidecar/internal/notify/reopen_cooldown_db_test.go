package notify

import (
	"testing"
	"time"
)

// Real receipt at 21:55, critical cooldown 15 minutes. Check the instant
// before expiry, the exact boundary and a reminder held until 07:00.
// Concurrent scans are covered in TestChannelReminderFairMemory.
func TestQuietCriticalCooldown(t *testing.T) {
	for _, mode := range []string{"boundary", "reminder", "other"} {
		t.Run(mode, func(t *testing.T) {
			o, seq := newOutboxDB(t, 200)
			insertTestRule(t, o.pool, o.ch, "finding_resolved", "info", true)
			d := o.dispatcher(t)
			d.SetAlertPolicy(testPolicy(t, "22:00", "07:00"))
			o.clock.now = jumpUTC(t, "12-01 21:55")
			first := FindingOpenedEvent("first", "slow", "orders", "bloat", "public.t", "warning")
			submitQuietChange(t, d, first, false)
			checkQuietDrain(t, d, 1)
			o.clock.Advance(5 * time.Minute)
			if mode == "reminder" {
				o.clock.Advance(time.Hour)
				r, err := d.DrainOutbox(t.Context())
				if err != nil || r != (DrainResult{Reminders: 1}) {
					t.Fatalf("expected deferred repeat, got %+v %v", r, err)
				}
			}
			close := FindingResolvedEvent("first", "orders", "bloat", "public.t", "warning")
			submitQuietChange(t, d, close, false)
			checkQuietDrain(t, d, 0)
			if mode == "other" {
				checkOtherRoute(t, d, o, seq)
				return
			}
			next := FindingOpenedEvent("urgent", "", "orders", "bloat", "public.t", "critical")
			submitQuietChange(t, d, next, false)
			if mode == "boundary" {
				o.clock.Advance(10*time.Minute - time.Microsecond)
				checkQuietDrain(t, d, 0)
				o.clock.Advance(time.Microsecond)
			}
			checkPageAfterQuiet(t, d, o, seq, true)
		})
	}
}

func checkOtherRoute(t *testing.T, d *Dispatcher, o *outboxDB, seq *statusSeq) {
	t.Helper()
	other := FindingOpenedEvent("urgent", "", "orders", "bloat", "public.s", "critical")
	submitQuietChange(t, d, other, false)
	checkQuietDrain(t, d, 1)
	checkQuietDrain(t, d, 0)
	if hits, ok := seq.counts(); hits != 2 || ok != 2 {
		t.Fatalf("unrelated close was brought forward, got %d/%d", hits, ok)
	}
	const pending = `SELECT count(*) FROM sage.notification_outbox
		WHERE channel_id=$1 AND event='finding_resolved' AND status='pending'
		AND next_attempt_at='2026-12-02 07:00+00'::timestamptz`
	if n := o.count(t, pending); n != 1 {
		t.Fatalf("expected one unrelated closure still held until 07:00, got %d", n)
	}
}
