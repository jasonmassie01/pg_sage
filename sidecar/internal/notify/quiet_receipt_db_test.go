package notify

import (
	"strings"
	"testing"
	"time"
)

// Use an actual PostgreSQL outbox and the local test receiver.
// The clock controls quiet hours. No concurrent access is needed for these
// single-worker losses. The existing two-dispatcher test covers concurrency.
func TestQuietRecoveryReceipt(t *testing.T) {
	for _, mode := range []string{"baseline", "unseen", "reminder", "replacement"} {
		t.Run(mode, func(t *testing.T) {
			o, seq := newOutboxDB(t, 200)
			insertTestRule(t, o.pool, o.ch, "finding_resolved", "info", true)
			o.clock.now = time.Date(2026, 12, 20, 21, 30, 0, 0, time.UTC)
			d := o.dispatcher(t)
			d.SetAlertPolicy(testPolicy(t, "22:00", "07:00"))
			quietSequence(t, mode, d, o)
			want := 2
			if mode == "unseen" {
				want = 0
			}
			o.clock.Advance(7 * time.Hour)
			checkQuietDrain(t, d, 0)
			o.clock.Advance(90 * time.Minute)
			checkQuietDrain(t, d, want/2)
			checkQuietDrain(t, d, 0)
			if hits, n := seq.counts(); hits != want || n != want {
				t.Fatalf("local receiver got %d/%d successful, want %d", n, hits, want)
			}
			if want == 2 {
				text, _ := seq.bodies[1]["text"].(string)
				if !strings.Contains(text, "Resolved: first") {
					t.Fatalf("wrong quiet-hours delivery: %q", text)
				}
			}
		})
	}
}

func quietSequence(t *testing.T, mode string, d *Dispatcher, o *outboxDB) {
	t.Helper()
	emit := func(title string, close bool) {
		t.Helper()
		e := FindingOpenedEvent(title, "probe", "orders", "bloat", "public.t", "warning")
		if close {
			e = FindingResolvedEvent(title, "orders", "bloat", "public.t", "warning")
		}
		r, err := d.Submit(t.Context(), e)
		if err != nil || r.Refused != 0 || r.Enqueued+r.Suppressed != 1 {
			t.Fatalf("submit %q close %t: %+v, %v", title, close, r, err)
		}
	}
	if mode != "unseen" {
		emit("first", false)
		checkQuietDrain(t, d, 1)
	}
	o.clock.Advance(time.Hour)
	if mode == "reminder" {
		got, err := d.DrainOutbox(t.Context())
		if err != nil || got.Reminders != 1 || got.Sent != 0 {
			t.Fatalf("schedule reminder at 22:30: %+v, %v", got, err)
		}
	}
	if mode != "unseen" {
		emit("first", true)
	}
	if mode == "replacement" || mode == "unseen" {
		o.clock.Advance(5 * time.Minute)
		emit("next", false)
		checkQuietDrain(t, d, 0)
		o.clock.Advance(5 * time.Minute)
		emit("next", true)
	}
}

func checkQuietDrain(t *testing.T, d *Dispatcher, sent int) {
	t.Helper()
	got, err := d.DrainOutbox(t.Context())
	if err != nil || got.Sent != sent || got.Retried != 0 {
		t.Errorf("at %v want %d deliveries, got %+v, %v", d.clock(), sent, got, err)
	}
}
