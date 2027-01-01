package notify

import (
	"testing"
	"time"
)

// A silent stamped close must be terminal at insertion. Replacing the
// current route must not make an old source retry eligible to send again.
func TestDeliveryJoinSilentReceipt(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			f := leaseCatalog(t, backend)
			a := firstJoinEpisode(t, f, "upgrade")
			resolveJoinUpgrade(t, f, a)
			enableJoinChannel(t, f, false)
			close := currentReturnClose(a)
			for range 2 {
				requireNoJoinedDelivery(t, f, close)
			}
			key := OutboxEntry{DedupKey: a.DedupKey}
			checkReturnRows(t, f, key, "cancelled", 1)
			checkReturnRows(t, f, key, "pending", 0)
			f.clock.Advance(time.Hour)
			rows, err := f.d.outbox.ClaimDue(t.Context(), f.clock.Now(), 4)
			if err != nil || len(rows) != 0 {
				t.Fatalf("silent close was claimable: %d rows, %v", len(rows), err)
			}
			enableJoinChannel(t, f, true)
			restartChannelClock(t, f)
			b, _ := joinUpgrade(t, f)
			f.submit(t, b)
			requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
			returnOnlyClose(t, f, a, false)
			checkReturnRows(t, f, key, "cancelled", 1)
			checkSecondRoutes(t, f, []int{f.sink.calls[0].Channel.ID}, b, true)
		})
	}
}
