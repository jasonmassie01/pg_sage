package notify

import (
	"testing"
	"time"
)

// Keep the delivery before the quiet period inside the restarted cooldown.
// Only the real receipt establishes the boundary. The queued promotion did
// not send. Reopening under the same key must not reset the clock to zero.
func TestDeliveryJoinReceiptBoundary(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		t.Run(store, func(t *testing.T) {
			f, close := cancelledPromotion(t, store, "table_bloat")
			next := ordinaryJoinOpening("again", "critical")
			f.submit(t, next)
			f.clock.Advance(3*time.Minute - time.Microsecond)
			requireReturnDrain(t, f, DrainResult{}, 1)
			f.clock.Advance(time.Microsecond)
			requirePromptPair(t, f)
			checkJoinRecovery(t, f, close)
			got := f.sink.calls[2].Event
			if got.Resolve || got.Severity != "critical" || got.Subject != next.Subject {
				t.Fatalf("expected the reopening at the real boundary, got %+v", got)
			}
			requireReturnDrain(t, f, DrainResult{}, 3)
		})
	}
}

func TestDeliveryJoinNewUpgradeAfterPromotion(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		t.Run(store, func(t *testing.T) {
			f, close := cancelledPromotion(t, store, "upgrade_readiness")
			f.clock.now = time.Date(2026, 12, 24, 7, 0, 0, 0, time.UTC)
			requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
			checkJoinRecovery(t, f, close)
			f.clock.Advance(time.Minute)
			next, _ := joinUpgrade(t, f)
			if next.DedupKey != close.DedupKey || next.Data["finding_id"] == close.Data["finding_id"] {
				t.Fatal("expected a new episode for the same upgrade check")
			}
			f.submit(t, next)
			requireReturnDrain(t, f, DrainResult{Sent: 1}, 3)
			got := f.sink.calls[2].Event
			if got.Resolve || got.Severity != "warning" ||
				got.Data["finding_id"] != next.Data["finding_id"] {
				t.Fatalf("expected only the new upgrade warning, got %+v", got)
			}
			requireReturnDrain(t, f, DrainResult{}, 3)
		})
	}
}

func cancelledPromotion(t *testing.T, store, category string) (*subscriptionCatalog, Event) {
	t.Helper()
	f := leaseCatalog(t, store)
	setReturnQuietRepeats(t, f, 0, 0)
	f.clock.now = time.Date(2026, 12, 23, 21, 59, 0, 0, time.UTC)
	first := openJoinInfo(t, f, category)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
	f.clock.Advance(6 * time.Minute)
	setJoinSeverity(t, f, &first, "warning")
	f.submit(t, first)
	requireReturnDrain(t, f, DrainResult{}, 1)
	f.clock.Advance(5 * time.Minute)
	close := resolveJoinInfo(t, f, first)
	f.submit(t, close)
	requireReturnDrain(t, f, DrainResult{}, 1)
	restartChannelClock(t, f)
	f.clock.Advance(time.Minute)
	return f, close
}
