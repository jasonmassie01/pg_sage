package notify

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The original channel was local to the former process. Exercise the real
// cutover journal and capture only the final route in the replacement.
func TestSignalDeliveryCutoverRuleDisabled(t *testing.T) {
	f := newSubscriptionCatalog(t)
	f.change(t, `UPDATE sage.findings SET status='resolved', resolved_at=now(),
		detail=detail || '{"resolution":"rule_disabled"}'::jsonb
		WHERE object_identifier=$1`)
	f.change(t, `INSERT INTO sage.alert_log (finding_id,severity,channel,dedup_key,status)
		SELECT id,severity,'pagerduty',category || ':' || object_identifier,'sent'
		FROM sage.findings WHERE object_identifier=$1`)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		const remove = "DELETE FROM sage.alert_log WHERE dedup_key=$1"
		if _, err := f.db.Exec(ctx, remove, "subscription_errors:"+f.key); err != nil {
			t.Errorf("remove cutover entries: %v", err)
		}
	})
	ch := Channel{ID: 1, Type: "teams", Enabled: true}
	for i := range 2 {
		got, err := ResolveLegacyPages(t.Context(), f.db, "orders", f.d, ch)
		if err != nil || got.Resolved != 1-i || f.sink.callCount() != 1 {
			t.Fatalf("expected one close across two polls: %+v %v", got, err)
		}
	}
	e := f.sink.calls[0].Event
	if !e.Resolve || strings.Contains(e.Subject, "Resolved") ||
		!strings.Contains(e.Body, "unverified") || e.Data["resolution"] != "identity_retired" {
		t.Errorf("disabled rule claimed recovery: %+v", e)
	}
}
