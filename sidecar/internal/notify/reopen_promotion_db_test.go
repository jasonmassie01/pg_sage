package notify

import (
	"testing"
	"time"
)

// The only receipt is for the original info opening. After a restart, compare
// the durable store with memory. A cancelled promotion due at 07:00 should not
// consume a second cooldown. Other tests cover competing claims and retries.
func TestDeliveryJoinReopenAfterPromotion(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		for _, severity := range []string{"info", "warning", "critical"} {
			t.Run(store+"/"+severity, func(t *testing.T) {
				f := leaseCatalog(t, store)
				setReturnQuietRepeats(t, f, 0, 0)
				f.clock.now = time.Date(2026, 12, 23, 21, 50, 0, 0, time.UTC)
				first := openJoinInfo(t, f, "table_bloat")
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
				f.clock.Advance(15 * time.Minute)
				first.Severity = "warning"
				f.submit(t, first)
				requireReturnDrain(t, f, DrainResult{}, 1)
				f.clock.Advance(5 * time.Minute)
				close := currentReturnClose(first)
				f.submit(t, close)
				requireReturnDrain(t, f, DrainResult{}, 1)
				restartChannelClock(t, f)
				if severity != "critical" {
					f.clock.now = time.Date(2026, 12, 24, 7, 0, 0, 0, time.UTC)
					requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
				}
				f.clock.Advance(time.Minute)
				next := ordinaryJoinOpening("return", severity)
				f.submit(t, next)
				if severity == "critical" {
					requirePromptPair(t, f)
				} else {
					requireReturnDrain(t, f, DrainResult{Sent: 1}, 3)
				}
				checkJoinRecovery(t, f, close)
				got := f.sink.calls[2].Event
				if got.Resolve || got.Severity != severity || got.Subject != next.Subject {
					t.Fatalf("wrong reopening after recovery: %+v", got)
				}
				requireReturnDrain(t, f, DrainResult{}, 3)
			})
		}
	}
}

// Memory can drain both rows in order. PostgreSQL claims the oldest
// row per key. Neither path should require the clock to move again.
func requirePromptPair(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	got, err := f.d.DrainOutbox(t.Context())
	if err != nil || got != (DrainResult{Sent: 1}) && got != (DrainResult{Sent: 2}) {
		t.Fatalf("expected recovery before urgent alert: %+v, %v", got, err)
	}
	if len(f.sink.calls) != 1+got.Sent {
		t.Fatalf("got %d calls, expected %d", len(f.sink.calls), 1+got.Sent)
	}
	requireReturnDrain(t, f, DrainResult{Sent: 2 - got.Sent}, 3)
}
