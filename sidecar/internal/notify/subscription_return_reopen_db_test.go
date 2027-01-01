package notify

import (
	"testing"
	"time"
)

// An explicit matching close ends the deduplication interval. A later open
// can keep its finding ID and creation time. No action or publisher runs.
func TestSubscriptionChannelReturnReopen(t *testing.T) {
	for _, kind := range []string{"memory", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			f := leaseCatalog(t, kind)
			a := returnGuardOpening(t, f, false)
			requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
			f.change(t, finishWarning)
			f.submit(t, aliasClosure(a))
			requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
			if !f.sink.calls[1].Event.Resolve {
				t.Fatal("explicit closure never reached its original route")
			}
			f.clock.Advance(15 * time.Minute)
			f.change(t, `UPDATE sage.findings SET status='open',resolved_at=NULL
				WHERE object_identifier=$1`)
			nextReturnEpisode(t, f, false)
			requireReturnDrain(t, f, DrainResult{Sent: 1}, 3)
			f.clock.Advance(30 * time.Second)
			replayOriginalNotice(t, f, a)
			checkAliasOpening(t, f, 3)
			finishAliasEpisode(t, f, a, 3)
		})
	}
}
