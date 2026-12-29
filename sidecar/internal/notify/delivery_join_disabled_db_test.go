package notify

import (
	"testing"
	"time"
)

// The receiver refused the first lookup, then was disabled before retry.
// Matching recovery and retirement stop local reminders without sending.
// A replay of that accepted close must stay silent after re-enabling it.
func TestDeliveryJoinDisabledRecovery(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		for _, mode := range []string{"recovered", "retired", "subscription"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, backend)
				category := "upgrade"
				if mode == "subscription" {
					category = mode
				}
				a := firstJoinEpisode(t, f, category)
				setJoinSource(t, f, a, false)
				if mode == "recovered" {
					refuseJoinUpgradeClose(t, f, a)
				}
				close := currentReturnClose(a)
				if mode == "retired" {
					close.Data["resolution"] = IdentityRetired
				}
				enableJoinChannel(t, f, false)
				for range 2 {
					requireNoJoinedDelivery(t, f, close)
				}
				ids := []int{f.sink.calls[0].Channel.ID}
				checkSecondRoutes(t, f, ids, a, false)
				enableJoinChannel(t, f, true)
				restartChannelClock(t, f)
				setReturnQuietRepeats(t, f, 0, 30)
				f.clock.Advance(time.Hour)
				requireReturnDrain(t, f, DrainResult{}, 1)
				requireNoJoinedDelivery(t, f, close)
				requireReturnDrain(t, f, DrainResult{}, 1)
			})
		}
	}
}
