package notify

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// The deferred item is either an original alert or a repeat. A delivered
// alert still requires its close, even if a later reminder waits until 07:00.
func TestSubscriptionChannelReturnQuietClose(t *testing.T) {
	for _, kind := range []string{"postgres", "memory"} {
		for _, mode := range []string{"subscription", "ordinary", "deferred"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, kind)
				f.clock.now = time.Date(2026, 12, 23, 21, 40, 0, 0, time.UTC)
				setReturnQuietRepeats(t, f, 0, 30)
				if mode == "deferred" {
					checkUnseenReturnWarning(t, f)
					return
				}
				var e Event
				if mode == "ordinary" {
					e = FindingOpenedEvent("pressure", "", "orders", "bloat", "public.t", "warning")
					f.submit(t, e)
				} else {
					e = returnGuardOpening(t, f, true)
				}
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
				f.clock.Advance(30 * time.Minute)
				requireReturnDrain(t, f, DrainResult{Reminders: 1}, 1)
				f.clock.Advance(time.Minute)
				if mode == "subscription" {
					f.change(t, finishWarning)
				}
				f.submit(t, currentReturnClose(e))
				checkMorningClose(t, f, e)
				if mode == "subscription" {
					f.change(t, `UPDATE sage.findings SET status='open',resolved_at=NULL
						WHERE object_identifier=$1`)
					f.submit(t, e)
					requireReturnDrain(t, f, DrainResult{Sent: 1}, 3)
					if f.sink.calls[2].Event.Resolve || f.sink.calls[2].Event.Data["reminder"] == true {
						t.Fatal("a handled close must permit another opening")
					}
				}
			})
		}
	}
}

func checkMorningClose(t *testing.T, f *subscriptionCatalog, opening Event) {
	t.Helper()
	f.clock.Advance(8*time.Hour + 49*time.Minute - time.Second)
	requireReturnDrain(t, f, DrainResult{}, 1)
	f.clock.Advance(time.Second)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
	got := f.sink.calls[1].Event
	if !got.Resolve || got.Data["reminder"] == true || got.DedupKey != opening.DedupKey ||
		got.Data["finding_created_at"] != opening.Data["finding_created_at"] ||
		strings.Contains(got.Body, "ended before the earlier message") {
		t.Fatalf("expected only the matching recovery after the delivered warning: %+v", got)
	}
	f.clock.Advance(30 * time.Minute)
	requireReturnDrain(t, f, DrainResult{}, 2)
}

func checkUnseenReturnWarning(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	f.clock.Advance(30 * time.Minute)
	e := returnGuardOpening(t, f, true)
	requireReturnDrain(t, f, DrainResult{}, 0)
	f.clock.Advance(time.Minute)
	f.change(t, finishWarning)
	got, err := f.d.Submit(t.Context(), currentReturnClose(e))
	if err != nil || got != (DispatchResult{Suppressed: 1}) {
		t.Fatalf("withdrawing an unseen opener: %+v, %v", got, err)
	}
	f.clock.Advance(9 * time.Hour)
	requireReturnDrain(t, f, DrainResult{}, 0)
}

// The first worker may resume either before channel lookup or inside it.
// Only PostgreSQL reclaims the real lease. The lookup and capture are local.
type pausedCloseLookup struct {
	RuleStore
	pause func()
	fail  bool
}

func (s pausedCloseLookup) Channel(ctx context.Context, id int) (*Channel, error) {
	s.pause()
	if s.fail {
		return nil, errors.New("transient close lookup")
	}
	return s.RuleStore.Channel(ctx, id)
}

func TestSubscriptionChannelReturnCloseLease(t *testing.T) {
	for _, mode := range []string{"send", "lookup", "inside_send", "inside_lookup", "live"} {
		t.Run(mode, func(t *testing.T) {
			f := leaseCatalog(t, "postgres")
			a := returnGuardOpening(t, f, false)
			requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
			f.change(t, finishWarning)
			f.submit(t, currentReturnClose(a))
			first := claimReturnOpening(t, f)
			if first.Event != "finding_resolved" {
				t.Fatalf("expected the original closure, got %q", first.Event)
			}
			if mode == "live" {
				got := failReturnLookup(t, f.d, first, f.clock.Now(), errors.New("temporary"))
				if got != "pending" {
					t.Fatalf("live lookup failed without a retry: %q", got)
				}
				f.clock.Advance(29 * time.Second)
				requireReturnDrain(t, f, DrainResult{}, 1)
				f.clock.Advance(time.Second)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
			} else {
				resumeOldCloser(t, f, first, mode)
			}
			checkReturnRows(t, f, first, "sent", 1)
			f.clock.Advance(time.Minute)
			requireReturnDrain(t, f, DrainResult{}, 2)
			if !f.sink.calls[1].Event.Resolve ||
				f.sink.calls[1].Event.Data["finding_created_at"] != a.Data["finding_created_at"] {
				t.Fatal("expected just the confirmed matching closure")
			}
		})
	}
}

func resumeOldCloser(t *testing.T, f *subscriptionCatalog, first OutboxEntry, mode string) {
	t.Helper()
	batch := f.clock.Now()
	store := f.d.store
	complete := func() {
		f.d.store = store
		f.clock.Advance(outboxLease + time.Second)
		second := claimReturnOpening(t, f)
		if second.ID != first.ID || !second.claimedUntil.After(first.claimedUntil) {
			t.Fatal("the second worker must own the original closure under a new lease")
		}
		if got := f.d.attempt(t.Context(), second, f.clock.Now()); got != "sent" {
			t.Fatalf("live close attempt returned %q", got)
		}
		checkReturnRows(t, f, first, "sent", 1)
	}
	if strings.HasPrefix(mode, "inside_") {
		f.d.store = pausedCloseLookup{store, complete, mode == "inside_lookup"}
	} else {
		complete()
		if mode == "lookup" {
			f.d.store = returnLookupFailure{store, errors.New("transient close lookup")}
		}
	}
	outcome := f.d.attempt(t.Context(), first, batch)
	f.d.store = store
	if outcome != "cancelled" || f.sink.callCount() != 2 {
		t.Errorf("a superseded closure remained active: %q, %d calls", outcome, f.sink.callCount())
	}
}
