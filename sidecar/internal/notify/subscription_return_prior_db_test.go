package notify

import (
	"testing"
	"time"
)

// Exercise shared finding policy without subscription-only routing. The
// second opening has no delivery, but the first close is still owed.
func TestSubscriptionChannelReturnPriorClose(t *testing.T) {
	for _, kind := range []string{"memory", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			f := leaseCatalog(t, kind)
			f.clock.now = time.Date(2026, 12, 23, 21, 40, 0, 0, time.UTC)
			setReturnQuietRepeats(t, f, 0, 0)
			a := FindingOpenedEvent("first warning", "", "orders", "bloat", "public.t", "warning")
			f.submit(t, a)
			requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
			f.clock.Advance(21 * time.Minute)
			first := currentReturnClose(a)
			first.Subject = "First warning cleared"
			f.submit(t, first)
			requireReturnDrain(t, f, DrainResult{}, 1)
			f.clock.Advance(4 * time.Minute)
			b := FindingOpenedEvent("next warning", "", "orders", "bloat", "public.t", "warning")
			f.submit(t, b)
			requireReturnDrain(t, f, DrainResult{}, 1)
			f.clock.Advance(5 * time.Minute)
			got, err := f.d.Submit(t.Context(), currentReturnClose(b))
			if err != nil || got != (DispatchResult{Suppressed: 1}) {
				t.Fatalf("unseen warning should be withdrawn: %+v %v", got, err)
			}
			f.clock.Advance(8*time.Hour + 50*time.Minute)
			requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
			close := f.sink.calls[1].Event
			if !close.Resolve || close.Subject != first.Subject || close.DedupKey != a.DedupKey {
				t.Fatalf("expected the first warning's close, got %+v", close)
			}
			requireReturnDrain(t, f, DrainResult{}, 2)
		})
	}
}
