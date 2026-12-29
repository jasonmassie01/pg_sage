package notify

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Exercise an old combined close already on disk when the dispatcher is upgraded.
func TestSignalDeliveryHistoryRetirement(t *testing.T) {
	r := newSubscriptionDelivery(t, "subscription-oid:82")
	open := r.open()
	e := retiredSubscriptionAlert(open)
	e.Body = "The issue ended before the earlier message could be delivered.\n" + e.Body
	payload, err := encodeEvent(e)
	if err != nil {
		t.Fatal(err)
	}
	row := OutboxEntry{Database: "orders", ChannelID: 1, DedupKey: e.DedupKey,
		Event: e.Type, Payload: payload, NextAttemptAt: r.clock.Now()}
	if err := r.store.Enqueue(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	if got := r.drain(t); got.Sent != 1 || r.sink.callCount() != 1 {
		t.Fatalf("pending retirement was lost: %+v", got)
	}
	checkRetiredSubscription(t, open, r.sink.calls[0].Event)
}

func durableSubscriptionClock(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	id := insertTestChannel(t, f.db, "astra-long-hold", "teams", nil, true)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, q := range []string{
			"DELETE FROM sage.notification_log WHERE channel_id=$1",
			"DELETE FROM sage.notification_channels WHERE id=$1",
		} {
			if _, err := f.db.Exec(ctx, q, id); err != nil {
				t.Errorf("remove local notification data: %v", err)
			}
		}
	})
	insertTestRule(t, f.db, id, "finding_opened", "info", true)
	store := NewPoolStore(f.db, nil)
	f.d = NewDispatcherWithStore(store, func(string, string, ...any) {})
	f.d.now = f.clock.Now
	f.d.RegisterSender(f.sink)
	f.d.UseOutbox(store)
	f.d.SetAlertPolicy(testPolicy(t, "", ""))
	f.bind(t.Context(), "orders", f.db)
}

// Concurrent drains are covered in TestSignalDeliveryBindingLifetime.
// These transitions intentionally advance a single scheduler by whole intervals.
func TestSignalDeliveryHistoryLongHold(t *testing.T) {
	for _, backend := range []string{"postgres", "memory"} {
		t.Run(backend, func(t *testing.T) {
			f := newSubscriptionCatalog(t)
			if backend == "postgres" {
				durableSubscriptionClock(t, f)
			}
			f.change(t, `UPDATE sage.findings SET detail=detail || '{"evidence_pending":true}'::jsonb
				WHERE object_identifier=$1`)
			f.submit(t, f.open())
			if got := f.drain(t); got.Retried != 1 || got.Sent != 0 {
				t.Fatalf("missing hold: %+v", got)
			}
			for range 2 {
				f.clock.Advance(4 * time.Hour)
				if got := f.drain(t); got.Reminders != 0 || got.Sent != 0 {
					t.Errorf("queued a repeat while the first alert was held: %+v", got)
				}
			}
			f.reuseOldName(t)
			f.change(t, refreshedSubscription)
			f.clock.Advance(time.Minute)
			for range 4 {
				f.drain(t)
			}
			if f.sink.callCount() != 1 || f.sink.calls[0].Event.Data["reminder"] == true ||
				!strings.Contains(f.sink.calls[0].Event.Subject, "astra_new") {
				t.Fatalf("wanted one verified opening, got %+v", f.sink.calls)
			}
			f.clock.Advance(4 * time.Hour)
			if got := f.drain(t); got.Sent != 1 || got.Reminders != 1 ||
				f.sink.calls[1].Event.Data["reminder"] != true {
				t.Fatalf("legitimate next repeat did not arrive: %+v", got)
			}
		})
	}
}
