package notify

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestSignalDeliveryLegacyCutover(t *testing.T) {
	f := newSubscriptionCatalog(t)
	f.change(t, `UPDATE sage.findings SET status='resolved', resolved_at=now(),
		detail=detail || '{"resolution":"identity_retired"}'::jsonb
		WHERE object_identifier=$1`)
	key := "subscription_errors:" + f.key
	f.change(t, `INSERT INTO sage.alert_log (finding_id,severity,channel,dedup_key,status)
		SELECT id,severity,'pagerduty',category || ':' || object_identifier,'sent'
		FROM sage.findings WHERE object_identifier=$1`)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		const remove = "DELETE FROM sage.alert_log WHERE dedup_key=$1"
		if _, err := f.db.Exec(ctx, remove, key); err != nil {
			t.Errorf("clean up legacy route: %v", err)
		}
	})
	ch := Channel{ID: 1, Type: "teams", Enabled: true}
	got, err := ResolveLegacyPages(t.Context(), f.db, "orders", f.d, ch)
	if err != nil || got.Resolved != 1 || f.sink.callCount() != 1 {
		t.Fatalf("legacy close lost: %+v %v", got, err)
	}
	e := f.sink.calls[0].Event
	if !e.Resolve || e.DedupKey != LegacyPagerDutyKey("orders", key) ||
		e.Data["legacy_cutover"] != true || e.Data["resolution"] != "identity_retired" ||
		strings.Contains(e.Subject, "Resolved") || !strings.Contains(e.Body, "unverified") {
		t.Errorf("legacy close claimed a recovery: %+v", e)
	}
	if got, err := ResolveLegacyPages(t.Context(), f.db, "orders", f.d, ch); err != nil ||
		got.Resolved != 0 || f.sink.callCount() != 1 {
		t.Errorf("duplicate retirement on the next sweep: %+v %v", got, err)
	}
}

func TestSignalDeliveryLegacyOutageControl(t *testing.T) {
	r := newSubscriptionDelivery(t, "")
	e := FindingOpenedEvent("Database unavailable", "Check access.", "orders",
		"database_unreachable", "orders", "critical")
	r.submit(t, e)
	if got := r.drain(t); got.Sent != 1 || r.sink.calls[0].Event.Subject != e.Subject {
		t.Fatalf("unbound database blocked its outage: %+v", got)
	}
	r.clock.Advance(4 * time.Hour)
	if got := r.drain(t); got.Reminders != 1 || got.Sent != 1 ||
		r.sink.calls[1].Event.Data["reminder"] != true {
		t.Fatalf("unrelated outage lost its repeat: %+v", got)
	}
	close := FindingResolvedEvent("Reachable", "orders", "database_unreachable",
		"orders", "critical")
	r.submit(t, close)
	if got := r.drain(t); got.Sent != 1 || r.sink.callCount() != 3 {
		t.Fatalf("missing recovery: %+v", got)
	}
	sent := r.sink.calls[2].Event
	b := teamsMessageFor(Channel{}, sent, sent.Body).Attachments[0].Content.Body[0]
	if !sent.Resolve || b.Color != "Good" || !strings.HasPrefix(b.Text, "Resolved") ||
		!strings.Contains(sent.Body, "no longer detected") {
		t.Errorf("lost the measured recovery: %+v %+v", sent, b)
	}
}
