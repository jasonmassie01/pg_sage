package notify

import (
	"testing"
	"time"
)

// Exercise the public scheduler and dispatcher with real catalog validation.
// Submit, escalation and drain happen in order. Other tests interleave claims.
func TestSignalDeliveryQuietEscalation(t *testing.T) {
	f := newSubscriptionCatalog(t)
	f.d.SetAlertPolicy(testPolicy(t, "22:00", "07:00"))
	f.clock.now = time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	opening := f.open()
	warning := f.open()
	warning.Severity = "warning"
	f.submit(t, warning)
	if got := f.drain(t); got.Sent != 0 || f.sink.callCount() != 0 {
		t.Fatalf("warning bypassed quiet hours: %+v", got)
	}
	f.clock.Advance(5 * time.Minute)
	f.submit(t, opening)
	if got := f.drain(t); got.Sent != 1 || f.sink.callCount() != 1 ||
		f.sink.calls[0].Event.Severity != "critical" {
		t.Fatalf("superseding critical alert missing: %+v, sent %d", got, f.sink.callCount())
	}
	st := f.store.States()[0]
	if !st.FirstSentAt.Equal(f.clock.now) || st.Severity != "critical" || !st.Open {
		t.Fatalf("wrong first delivery or route: %+v", st)
	}
	f.clock.Advance(time.Minute)
	if got := f.drain(t); got.Sent != 0 || f.sink.callCount() != 1 {
		t.Fatalf("repeated the cancelled warning or critical: %+v", got)
	}
}
