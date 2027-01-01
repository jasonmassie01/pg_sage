package notify

import (
	"context"
	"slices"
	"testing"
	"time"
)

// Keep the sender in this process. An explicit finding route receives
// warning A and critical B. A page-only route should receive just B.
func localSubscriptionRoute(t *testing.T, f *subscriptionCatalog, name, event string) int {
	t.Helper()
	id := insertTestChannel(t, f.db, name, "teams", nil, true)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, q := range []string{
			"DELETE FROM sage.notification_log WHERE channel_id=$1",
			"DELETE FROM sage.notification_channels WHERE id=$1",
		} {
			if _, err := f.db.Exec(ctx, q, id); err != nil {
				t.Errorf("remove test route %d: %v", id, err)
			}
		}
	})
	if event != ClassRuleEvent(ClassPage) {
		insertTestRule(t, f.db, id, event, "info", true)
	} else {
		const q = `INSERT INTO sage.notification_rules
            (channel_id, event, min_severity, enabled, delivery_class)
            VALUES ($1, $2, 'info', true, 'page')`
		if _, err := f.db.Exec(t.Context(), q, id, event); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func identifySubscriptionEpisode(t *testing.T, f *subscriptionCatalog, e Event) string {
	t.Helper()
	var id string
	var at time.Time
	const q = `SELECT id::text,created_at FROM sage.findings WHERE object_identifier=$1
        AND status='open' AND severity=$2 AND category='subscription_errors'`
	if err := f.db.QueryRow(t.Context(), q, f.key, e.Severity).Scan(&id, &at); err != nil {
		t.Fatalf("missing open %s finding: %v", e.Severity, err)
	}
	e.Data["finding_id"], e.Data["finding_created_at"] = id, at.UTC().Format(time.RFC3339Nano)
	return id
}

// Real catalog identity, synthetic severities on a disconnected subscriber.
// Deliver A at 21:40 and verify the closure waits when it stands alone.
func deferredSubscriptionClosure(t *testing.T, f *subscriptionCatalog) (int, Event) {
	t.Helper()
	f.clock.now = time.Date(2026, 12, 23, 21, 40, 0, 0, time.UTC)
	restartChannelClock(t, f)
	f.change(t, `UPDATE sage.findings SET severity='warning', title='rising errors'
        WHERE object_identifier=$1`)
	warning := FindingOpenedEvent("rising errors", "", "orders", "subscription_errors",
		f.key, "warning")
	id := identifySubscriptionEpisode(t, f, warning)
	f.submit(t, warning)
	if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != 1 ||
		f.sink.calls[0].Event.Severity != "warning" || f.sink.calls[0].Event.Resolve {
		t.Fatalf("missing warning before quiet hours: %+v", got)
	}
	f.clock.Advance(21 * time.Minute)
	close := FindingResolvedEvent("rising errors", "orders", "subscription_errors", f.key, "warning")
	close.Data["finding_id"], close.Data["finding_created_at"] = id, warning.Data["finding_created_at"]
	f.change(t, `UPDATE sage.findings SET status='resolved',resolved_at=now()
        WHERE object_identifier=$1 AND status='open'`)
	f.submit(t, close)
	if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 1 {
		t.Fatalf("closure did not wait during quiet hours: %+v", got)
	}
	f.clock.Advance(4 * time.Minute)
	f.change(t, `INSERT INTO sage.findings
        (category,severity,object_type,object_identifier,title,detail)
        SELECT category,'critical',object_type,object_identifier,'worker disabled',detail
        FROM sage.findings WHERE object_identifier=$1 AND status='resolved'`)
	critical := f.open()
	if next := identifySubscriptionEpisode(t, f, critical); next == id {
		t.Fatal("expected a distinct critical episode")
	}
	return f.sink.calls[0].Channel.ID, critical
}

func requireSubscriptionOrder(t *testing.T, f *subscriptionCatalog, all, page int) {
	t.Helper()
	order := map[int][]string{}
	for _, c := range f.sink.calls {
		e := c.Event
		if e.DedupKey != f.open().DedupKey || e.Resolve != (e.Type == "finding_resolved") {
			t.Fatalf("wrong key or transition: %+v", e)
		}
		order[c.Channel.ID] = append(order[c.Channel.ID], e.Severity+"/"+e.Type)
	}
	both := []string{"warning/finding_opened", "warning/finding_resolved", "critical/finding_opened"}
	only := []string{"critical/finding_opened"}
	if len(order) != 2 || !slices.Equal(order[all], both) || !slices.Equal(order[page], only) {
		t.Fatalf("delivery order at %s on both routes: %v", f.clock.Now(), order)
	}
}

func TestSubscriptionChannelOrderedClosure(t *testing.T) {
	for _, backend := range []string{"postgres", "memory"} {
		t.Run(backend, func(t *testing.T) {
			f := newSubscriptionCatalog(t)
			var page int
			if backend == "postgres" {
				durableSubscriptionClock(t, f)
				page = localSubscriptionRoute(t, f, "only-page", ClassRuleEvent(ClassPage))
			} else {
				page = f.store.AddChannel(Channel{Name: "only-page", Type: "teams", Enabled: true})
				f.store.AddRule(Rule{ChannelID: page, Enabled: true, MinSeverity: "critical",
					Event: "finding_opened"})
			}
			all, critical := deferredSubscriptionClosure(t, f)
			got, err := f.d.Submit(t.Context(), critical)
			if err != nil || got != (DispatchResult{Enqueued: 2}) {
				t.Fatalf("did not enqueue both critical openings: %+v %v", got, err)
			}
			restartChannelClock(t, f)
			// A PostgreSQL drain takes only the head of a channel's key.
			// Two drains must therefore suffice, at the same 22:05 instant.
			for range 2 {
				if got := f.drain(t); got.Retried+got.Cancelled+got.Failed != 0 {
					t.Fatalf("unexpected hold, cancellation or failure: %+v", got)
				}
			}
			requireSubscriptionOrder(t, f, all, page)
			f.clock.Advance(9 * time.Hour)
			if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 4 {
				t.Fatalf("delayed or duplicate message in the morning: %+v", got)
			}
		})
	}
}

// A page on another finding cannot release this key's quiet-hours closure.
func TestSubscriptionChannelOtherKey(t *testing.T) {
	f := newSubscriptionCatalog(t)
	durableSubscriptionClock(t, f)
	_, critical := deferredSubscriptionClosure(t, f)
	e := FindingOpenedEvent("table pressure", "", "orders", "bloat", "public.t", "critical")
	f.submit(t, e)
	if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != 2 ||
		f.sink.calls[1].Event.DedupKey != e.DedupKey {
		t.Fatalf("unrelated page changed the quiet route: %+v", got)
	}
	f.clock.Advance(8*time.Hour + 55*time.Minute - time.Second)
	if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 2 {
		t.Fatalf("unrelated event released the closure early: %+v", got)
	}
	f.clock.Advance(time.Second)
	if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != 3 ||
		!f.sink.calls[2].Event.Resolve || f.sink.calls[2].Event.DedupKey != critical.DedupKey {
		t.Fatalf("lost the 07:00 closure: %+v", got)
	}
}
