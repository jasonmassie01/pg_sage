package notify

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Two channels on one real control DB. Only their lookup delays are
// simulated. The older one consumes most of a drain's one-second budget.
// The healthy lookup needs more than the remainder, less than a fresh pass.
type limitedRecipient struct {
	RuleStore
	slow int
}

func (r limitedRecipient) Channel(ctx context.Context, id int) (*Channel, error) {
	wait := 600 * time.Millisecond
	if id == r.slow {
		wait = 750 * time.Millisecond
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(wait):
		if id == r.slow {
			return nil, errors.New("recipient lookup unavailable")
		}
		return r.RuleStore.Channel(ctx, id)
	}
}

func TestChannelReminderBudget(t *testing.T) {
	o, seq := newOutboxDB(t, 200)
	d := o.dispatcher(t)
	beginRecipient(t, o, d, "warning")
	o.clock.Advance(time.Hour)
	id := seedUnreadChannel(t, o, 1)
	d.store = limitedRecipient{d.store, id}
	total := 0
	for range 2 {
		queued, err := d.queueReminders(t.Context(), o.clock.Now())
		if err != nil {
			t.Fatalf("reminder scan: %v", err)
		}
		total += queued
	}
	if total != 1 {
		t.Fatalf("two scans queued %d reminders, want the one healthy channel", total)
	}
	d.store = o.store
	checkQuietDrain(t, d, 1)
	if hits, ok := seq.counts(); hits != 2 || ok != 2 {
		t.Fatalf("healthy reminder did not receive a fresh budget, got %d/%d", hits, ok)
	}
}

// A warning can become due while no worker is running. An accepted but
// never delivered row is cancelled when the issue clears after 07:00.
// Keep the existing combined resolution and never defer the new critical
// past a cooldown based on the most recent actual delivery.
func TestQuietCriticalUnclaimed(t *testing.T) {
	for _, test := range []struct {
		name     string
		seen     bool
		lateness time.Duration
	}{
		{"exact", false, 0},
		{"unseen", false, time.Minute},
		{"reminder", true, time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			o, seq := newOutboxDB(t, 200)
			insertTestRule(t, o.pool, o.ch, "finding_resolved", "info", true)
			d := o.dispatcher(t)
			d.SetAlertPolicy(testPolicy(t, "22:00", "07:00"))
			mode := "unseen"
			if test.seen {
				mode = "reminder"
			}
			pendingQuietAlert(t, d, o, mode)
			o.clock.now = jumpUTC(t, "12-02 07:00").Add(test.lateness)
			close := FindingResolvedEvent("first", "orders", "bloat", "public.t", "warning")
			submitQuietChange(t, d, close, false)
			checkQuietDrain(t, d, 1)
			o.clock.Advance(time.Minute)
			next := FindingOpenedEvent("urgent", "", "orders", "bloat", "public.t", "critical")
			submitQuietChange(t, d, next, false)
			checkPageAfterQuiet(t, d, o, seq, true)
		})
	}
}

func pendingQuietAlert(t *testing.T, d *Dispatcher, o *outboxDB, mode string) {
	t.Helper()
	o.clock.now = jumpUTC(t, "12-01 21:40")
	if mode == "unseen" {
		o.clock.Advance(time.Hour)
	}
	first := FindingOpenedEvent("first", "slow", "orders", "bloat", "public.t", "warning")
	submitQuietChange(t, d, first, false)
	if mode == "reminder" {
		checkQuietDrain(t, d, 1)
		o.clock.Advance(time.Hour)
		got, err := d.DrainOutbox(t.Context())
		if err != nil || got != (DrainResult{Reminders: 1}) {
			t.Fatalf("expected deferred repeat: %+v %v", got, err)
		}
	}
	checkQuietDrain(t, d, 0)
}
