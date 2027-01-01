package notify

import (
	"testing"
	"time"
)

// Keep the same actual subscriber, channel, worker clock, alias and severity.
// Vary one part of the episode stamp at a time. Across clusters the replacement
// may have started earlier and its finding ID may even be identical.
func TestSubscriptionChannelAliasEpisode(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		for _, mode := range []string{"sent", "pending", "leased", "same_time"} {
			t.Run(store+"/"+mode, func(t *testing.T) {
				f := newSubscriptionCatalog(t)
				if store == "postgres" {
					durableSubscriptionClock(t, f)
				}
				first := f.open()
				identifySubscriptionEpisode(t, f, first)
				f.submit(t, first)
				leased := priorAliasOpening(t, f, mode)
				prior := f.sink.callCount()
				if mode == "same_time" {
					f.change(t, `UPDATE sage.findings SET id=DEFAULT WHERE object_identifier=$1`)
				} else {
					f.change(t, `UPDATE sage.findings SET created_at=created_at-interval '10 minutes'
                        WHERE object_identifier=$1`)
				}
				next := f.open()
				identifySubscriptionEpisode(t, f, next)
				sameStart := first.Data["finding_created_at"] == next.Data["finding_created_at"]
				sameID := first.Data["finding_id"] == next.Data["finding_id"]
				if sameStart == sameID || sameStart != (mode == "same_time") {
					t.Fatal("fixture must change exactly one episode field")
				}
				restartChannelClock(t, f)
				f.submit(t, next)
				if leased != nil {
					if got := f.d.attempt(t.Context(), *leased, f.clock.Now()); got != "cancelled" {
						t.Errorf("superseded lease returned %q", got)
					}
				}
				checkAliasDuplicate(t, f, next)
				checkAliasOpening(t, f, prior)
				finishAliasEpisode(t, f, next, prior)
			})
		}
	}
}

func priorAliasOpening(t *testing.T, f *subscriptionCatalog, mode string) *OutboxEntry {
	t.Helper()
	switch mode {
	case "sent", "same_time":
		checkAliasOpening(t, f, 0)
	case "leased":
		rows, err := f.d.outbox.ClaimDue(t.Context(), f.clock.Now(), 1)
		if err != nil || len(rows) != 1 || rows[0].DedupKey != f.open().DedupKey {
			t.Fatalf("claim prior opening: %d rows, %v", len(rows), err)
		}
		return &rows[0]
	}
	return nil
}

func checkAliasOpening(t *testing.T, f *subscriptionCatalog, prior int) {
	t.Helper()
	if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != prior+1 ||
		f.sink.calls[prior].Event.Resolve ||
		f.sink.calls[prior].Event.DedupKey != f.open().DedupKey {
		t.Fatalf("one opening on the original key was due: %+v, calls=%d", got, f.sink.callCount())
	}
}

func checkAliasDuplicate(t *testing.T, f *subscriptionCatalog, e Event) {
	t.Helper()
	got, err := f.d.Submit(t.Context(), e)
	if err != nil || got != (DispatchResult{Suppressed: 1}) {
		t.Fatalf("duplicate opening changed the accepted route: %+v %v", got, err)
	}
}

func aliasClosure(e Event) Event {
	close := retiredSubscriptionAlert(e)
	close.Data["finding_id"] = e.Data["finding_id"]
	close.Data["finding_created_at"] = e.Data["finding_created_at"]
	return close
}

func finishAliasEpisode(t *testing.T, f *subscriptionCatalog, e Event, prior int) {
	t.Helper()
	checkAliasDuplicate(t, f, e)
	f.change(t, finishWarning)
	f.submit(t, aliasClosure(e))
	if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != prior+2 ||
		!f.sink.calls[prior+1].Event.Resolve ||
		f.sink.calls[prior+1].Event.Data["finding_created_at"] != e.Data["finding_created_at"] {
		t.Fatalf("expected a matching closure: %+v, calls=%d", got, f.sink.callCount())
	}
	f.clock.Advance(5 * time.Hour)
	if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != prior+2 {
		t.Fatalf("duplicate after matched closure: %+v", got)
	}
}

// Do not cancel an unrelated pending entry, even if its key and channel
// match. Reject a foreign close both before and after the real opening.
func TestSubscriptionChannelAliasClose(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		t.Run(store, func(t *testing.T) {
			f := newSubscriptionCatalog(t)
			if store == "postgres" {
				durableSubscriptionClock(t, f)
			}
			e := f.open()
			identifySubscriptionEpisode(t, f, e)
			f.submit(t, e)
			for _, key := range []string{"finding_created_at", "finding_id"} {
				close := aliasClosure(e)
				if key == "finding_created_at" {
					close.Data[key] = "2000-01-01T00:00:00Z"
				} else {
					close.Data[key] = "9223372036854775807"
				}
				requireForeignCloseHeld(t, f, close)
			}
			checkAliasOpening(t, f, 0)
			missing := aliasClosure(e)
			delete(missing.Data, "finding_created_at")
			requireForeignCloseHeld(t, f, missing)
			invalid := aliasClosure(e)
			invalid.Data["finding_id"] = int64(44)
			requireForeignCloseHeld(t, f, invalid)
			finishAliasEpisode(t, f, e, 0)
		})
	}
}

func requireForeignCloseHeld(t *testing.T, f *subscriptionCatalog, close Event) {
	t.Helper()
	got, err := f.d.Submit(t.Context(), close)
	if err != nil || got != (DispatchResult{Suppressed: 1}) {
		t.Errorf("unrelated closure reached current route: %+v %v", got, err)
	}
}
