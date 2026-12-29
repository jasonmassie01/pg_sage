package notify

import (
	"errors"
	"testing"
	"time"
)

// A failed source relay has no control-store receipt for its close. The same
// upgrade check then opens a new source row. Both rows are real and retain
// their own stamps. The first close can be retried only to an active channel.
func TestDeliveryJoinUpgradeRetry(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		for _, mode := range []string{"open", "closed", "disabled"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, backend)
				a := firstJoinEpisode(t, f, "upgrade")
				resolveJoinUpgrade(t, f, a)
				refuseJoinUpgradeClose(t, f, a)
				f.clock.Advance(40 * time.Minute)
				b, _ := joinUpgrade(t, f)
				if a.Data["finding_id"] == b.Data["finding_id"] || a.DedupKey != b.DedupKey ||
					a.Data["finding_created_at"] == b.Data["finding_created_at"] {
					t.Fatal("expected two distinct durable upgrade findings on one check")
				}
				f.submit(t, b)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
				if mode == "closed" {
					resolveJoinUpgrade(t, f, b)
					f.submit(t, currentReturnClose(b))
					requireReturnDrain(t, f, DrainResult{Sent: 1}, 3)
				}
				if mode == "disabled" {
					enableJoinChannel(t, f, false)
				}
				f.clock.Advance(time.Minute)
				restartChannelClock(t, f)
				returnOnlyClose(t, f, a, mode != "disabled")
				ids := []int{f.sink.calls[0].Channel.ID}
				checkSecondRoutes(t, f, ids, b, mode != "closed")
			})
		}
	}
}

func refuseJoinUpgradeClose(t *testing.T, f *subscriptionCatalog, opening Event) {
	t.Helper()
	store := f.d.store
	f.d.store = returnLookupFailure{store, errors.New("temporary receiver lookup failure")}
	got, err := f.d.Submit(t.Context(), currentReturnClose(opening))
	f.d.store = store
	if err != nil || got != (DispatchResult{Refused: 1}) {
		t.Fatalf("wanted one unaccepted recovery: %+v, %v", got, err)
	}
	requireReturnDrain(t, f, DrainResult{}, 1)
}
