package notify

import (
	"errors"
	"testing"
	"time"
)

// The relay can stop between accepting the outbox entry and acknowledging
// the source notice. At 30s its ordinary submission runs before the return
// scan. The opening already has a retry due at 40s on the control store.
func TestSubscriptionChannelReturnReplay(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		for _, mode := range []string{"lookup", "transport"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, backend)
				start := f.clock.Now()
				a := returnGuardOpening(t, f, false)
				f.clock.Advance(10 * time.Second)
				first := claimReturnOpening(t, f)
				prior := displaceReturningAttempt(t, f, first, mode == "transport")
				f.clock.Advance(20 * time.Second)
				f.change(t, `UPDATE sage.findings SET created_at=created_at+interval '1 hour'
					WHERE object_identifier=$1`)
				restartChannelClock(t, f)
				current := f.open()
				identifySubscriptionEpisode(t, f, current)
				if a.Data["finding_created_at"] != current.Data["finding_created_at"] ||
					a.Data["finding_id"] != current.Data["finding_id"] {
					t.Fatal("the returning notice must reference the original finding")
				}
				res, outs, err := f.d.SubmitWithOutcomes(t.Context(), current)
				if err != nil || res != (DispatchResult{Enqueued: 1}) || len(outs) != 1 ||
					outs[0].Status != OutcomeQueued || outs[0].ChannelID != first.ChannelID {
					t.Fatalf("the original route was not accepted: %+v %+v %v", res, outs, err)
				}
				resumeReturnGuard(t, f, a)
				requireRetryAt(t, f, first, start.Add(40*time.Second), prior)
			})
		}
	}
}

func displaceReturningAttempt(t *testing.T, f *subscriptionCatalog,
	row OutboxEntry, transport bool) int {
	t.Helper()
	if !transport {
		nextReturnEpisode(t, f, false)
		failReturnLookup(t, f.d, row, f.clock.Now(), errors.New("temporary channel lookup"))
		return 0
	}
	f.sink.failNext = true
	f.d.RegisterSender(replaceDuringFailure{f.sink, func() {
		nextReturnEpisode(t, f, false)
	}})
	if got := f.d.attempt(t.Context(), row, f.clock.Now()); got != "pending" {
		t.Fatalf("expected a retry, got %q", got)
	}
	f.d.RegisterSender(f.sink)
	checkReturnRows(t, f, row, "pending", 1)
	return 1
}
