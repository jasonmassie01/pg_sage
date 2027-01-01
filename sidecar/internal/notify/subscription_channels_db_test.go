package notify

import (
	"testing"
	"time"
)

// Recreate the dispatcher over the same durable store and disconnected
// subscription. Only the scheduler clock and capture sender are synthetic.
func restartChannelClock(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	policy, warnings := NewAlertPolicy(15,
		map[string]int{"critical": 0, "warning": 0, "info": 0}, "22:00", "07:00", "UTC")
	if len(warnings) != 0 {
		t.Fatalf("invalid policy: %v", warnings)
	}
	d := NewDispatcherWithStore(f.d.store, func(string, string, ...any) {})
	d.UseOutbox(f.d.outbox)
	d.now = f.clock.Now
	d.RegisterSender(f.sink)
	d.SetAlertPolicy(policy)
	f.d = d
	f.bind(t.Context(), "orders", f.db)
}

func TestSubscriptionChannelQuietRetirement(t *testing.T) {
	for _, backend := range []string{"postgres", "memory"} {
		t.Run(backend, func(t *testing.T) {
			f := newSubscriptionCatalog(t)
			if backend == "postgres" {
				durableSubscriptionClock(t, f)
			}
			f.clock.now = time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
			restartChannelClock(t, f)
			warning := f.open()
			warning.Severity = "warning"
			f.submit(t, warning)
			if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 0 {
				t.Fatalf("warning bypassed quiet hours: %+v", got)
			}
			f.clock.Advance(10 * time.Minute)
			retire := retiredSubscriptionAlert(warning)
			retire.Severity = "warning"
			got, err := f.d.Submit(t.Context(), retire)
			if err != nil || got != (DispatchResult{Suppressed: 1}) {
				t.Fatalf("retirement failed to cancel the pending warning: %+v %v", got, err)
			}
			restartChannelClock(t, f)
			f.clock.Advance(20 * time.Minute)
			f.submit(t, f.open())
			if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != 1 ||
				f.sink.calls[0].Event.Severity != "critical" || f.sink.calls[0].Event.Resolve {
				t.Fatalf("missing the 01:30 critical opening: %+v, sent %d", got, f.sink.callCount())
			}
			f.clock.Advance(6 * time.Hour)
			if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 1 {
				t.Fatalf("cancelled warning or duplicate escaped after quiet hours: %+v", got)
			}
		})
	}
}

// An actual critical delivery still enforces the configured cooldown.
// Interleave a second scheduler's duplicate with the waiting opening.
func TestSubscriptionChannelDeliveredCooldown(t *testing.T) {
	f := newSubscriptionCatalog(t)
	durableSubscriptionClock(t, f)
	restartChannelClock(t, f)
	f.submit(t, f.open())
	if got := f.drain(t); got.Sent != 1 || f.sink.callCount() != 1 {
		t.Fatalf("opening was never delivered: %+v", got)
	}
	f.clock.Advance(time.Minute)
	f.submit(t, retiredSubscriptionAlert(f.open()))
	if got := f.drain(t); got.Sent != 1 || !f.sink.calls[1].Event.Resolve {
		t.Fatalf("lost the closure after a real page: %+v", got)
	}
	peer := f.d
	restartChannelClock(t, f)
	f.submit(t, f.open())
	got, err := peer.Submit(t.Context(), f.open())
	if err != nil || got != (DispatchResult{Suppressed: 1}) {
		t.Fatalf("duplicate submission did not respect open state: %+v %v", got, err)
	}
	f.clock.Advance(14*time.Minute - time.Second)
	if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 2 {
		t.Fatalf("reopened inside cooldown: %+v", got)
	}
	f.clock.Advance(time.Second)
	if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != 3 ||
		f.sink.calls[2].Event.Resolve || f.sink.calls[2].Event.Severity != "critical" {
		t.Fatalf("expected one fresh critical after cooldown: %+v", got)
	}
}

// A superseded opening and a reminder must never consume
// a newer opening's state. Interleave a claimed warning and an escalation.
func TestSubscriptionChannelStaleClaim(t *testing.T) {
	f := newSubscriptionCatalog(t)
	durableSubscriptionClock(t, f)
	warning := f.open()
	warning.Severity = "warning"
	f.submit(t, warning)
	rows, err := f.d.outbox.ClaimDue(t.Context(), f.clock.Now(), 1)
	if err != nil || len(rows) != 1 || rows[0].DedupKey != warning.DedupKey {
		t.Fatalf("failed to claim warning: rows=%d, err=%v", len(rows), err)
	}
	f.clock.Advance(time.Second)
	f.submit(t, f.open())
	if status := f.d.attempt(t.Context(), rows[0], f.clock.Now()); status != "cancelled" {
		t.Fatalf("superseded claim finished with %s", status)
	}
	if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != 1 ||
		f.sink.calls[0].Event.Severity != "critical" {
		t.Fatalf("cancelled claim suppressed its replacement: %+v", got)
	}
	f.clock.Advance(4 * time.Hour)
	f.change(t, `UPDATE sage.findings SET severity='warning' WHERE object_identifier=$1`)
	if got := f.drain(t); got.Cancelled != 1 || got.Reminders != 1 || f.sink.callCount() != 1 {
		t.Fatalf("stale reminder was delivered: %+v", got)
	}
	f.clock.Advance(4 * time.Hour)
	f.change(t, `UPDATE sage.findings SET severity='critical' WHERE object_identifier=$1`)
	if got := f.drain(t); got.Sent != 1 || got.Reminders != 1 || f.sink.callCount() != 2 ||
		f.sink.calls[1].Event.Data["reminder"] != true {
		t.Fatalf("stale reminder retired a previously delivered page: %+v", got)
	}
}
