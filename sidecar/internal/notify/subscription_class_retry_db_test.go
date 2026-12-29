package notify

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Inject only the page-class read failure. The other rule reads, state,
// queue, catalog checks and later successful class lookup use PostgreSQL.
type subscriptionMissingPages struct {
	*PoolStore
	gap error
}

func (s subscriptionMissingPages) ClassRules(ctx context.Context, class Class) ([]Rule, error) {
	if class == ClassPage {
		return nil, s.gap
	}
	return s.PoolStore.ClassRules(ctx, class)
}

func TestSubscriptionChannelClassRetry(t *testing.T) {
	for _, event := range []string{"", "finding_opened", "finding_critical"} {
		t.Run("explicit="+event, func(t *testing.T) {
			f := newSubscriptionCatalog(t)
			page := localSubscriptionRoute(t, f, "page", ClassRuleEvent(ClassPage))
			var explicit int
			if event != "" {
				explicit = localSubscriptionRoute(t, f, "explicit", event)
			}
			pool := NewPoolStore(f.db, nil)
			gap := errors.New("page rule read interrupted")
			store := subscriptionMissingPages{PoolStore: pool, gap: gap}
			f.d = NewDispatcherWithStore(store, func(string, string, ...any) {})
			f.d.UseOutbox(pool)
			restartChannelClock(t, f)
			e := f.open()
			identifySubscriptionEpisode(t, f, e)
			res, outs, err := f.d.SubmitWithOutcomes(t.Context(), e)
			if !errors.Is(err, gap) {
				t.Errorf("class outage looked complete: result=%+v routes=%+v error=%v", res, outs, err)
			}
			want := 0
			if explicit != 0 {
				want = 1
			}
			if res != (DispatchResult{Enqueued: want}) || len(outs) != want ||
				want == 1 && (outs[0].ChannelID != explicit || outs[0].Status != OutcomeQueued) {
				t.Fatalf("lost the confirmed explicit route: result=%+v routes=%+v", res, outs)
			}
			if got := f.drain(t); got != (DrainResult{Sent: want}) || f.sink.callCount() != want {
				t.Fatalf("wrong explicit route delivery: %+v", got)
			}
			retrySubscriptionClass(t, f, e, pool, outs, page)
		})
	}
}

func retrySubscriptionClass(t *testing.T, f *subscriptionCatalog, e Event, pool *PoolStore,
	accepted []ChannelOutcome, page int) {
	t.Helper()
	// On restart the source replays its recorded successful channels.
	e.SkipChannels = map[int]bool{}
	for i, o := range accepted {
		if f.sink.calls[i].Channel.ID != o.ChannelID {
			t.Fatal("explicit receipt did not match transport")
		}
		e.SkipChannels[o.ChannelID] = true
	}
	f.d = NewDispatcherWithStore(pool, func(string, string, ...any) {})
	f.d.UseOutbox(pool)
	restartChannelClock(t, f)
	res, out, err := f.d.SubmitWithOutcomes(t.Context(), e)
	if err != nil || res != (DispatchResult{Enqueued: 1}) || len(out) != 1 ||
		out[0].ChannelID != page || out[0].Status != OutcomeQueued {
		t.Fatalf("retry did not isolate the recovered class route: %+v %+v %v", res, out, err)
	}
	if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != len(accepted)+1 ||
		f.sink.calls[len(accepted)].Channel.ID != page ||
		f.sink.calls[len(accepted)].Event.Severity != "critical" {
		t.Fatalf("lost the class page or duplicated explicit delivery: %+v", got)
	}
	if got := f.drain(t); got != (DrainResult{}) {
		t.Fatalf("late duplicate on replay: %+v", got)
	}
}

// A deliberate opt-out differs from a failed class read. The unrelated
// finding family keeps the pre-existing explicit-route fallback contract.
func TestSubscriptionChannelClassControls(t *testing.T) {
	f := newSubscriptionCatalog(t)
	pool := NewPoolStore(f.db, nil)
	f.d = NewDispatcherWithStore(pool, func(string, string, ...any) {})
	f.d.UseOutbox(pool)
	restartChannelClock(t, f)
	got, out, err := f.d.SubmitWithOutcomes(t.Context(), f.open())
	if err != nil || got != (DispatchResult{}) || len(out) != 0 || f.sink.callCount() != 0 {
		t.Fatalf("empty rules gave a delivery or an error: %+v %+v %v", got, out, err)
	}
	id := localSubscriptionRoute(t, f, "unrelated", "finding_opened")
	f.d.store = subscriptionMissingPages{PoolStore: pool, gap: errors.New("incomplete class")}
	e := FindingOpenedEvent("table pressure", "", "orders", "bloat", "public.t", "critical")
	got, out, err = f.d.SubmitWithOutcomes(t.Context(), e)
	if err != nil || got != (DispatchResult{Enqueued: 1}) || len(out) != 1 ||
		out[0].ChannelID != id || out[0].Status != OutcomeQueued {
		t.Fatalf("changed unrelated explicit routing: %+v %+v %v", got, out, err)
	}
	if got := f.drain(t); got.Sent != 1 || f.sink.callCount() != 1 ||
		f.sink.calls[0].Event.Data["category"] != "bloat" {
		t.Fatalf("lost ordinary finding: %+v", got)
	}
}

// Hold the earlier closure across a second worker and a failed send.
// Do not shorten transport backoff just because a new opening is urgent.
func TestSubscriptionChannelCloseRetry(t *testing.T) {
	for _, backend := range []string{"postgres", "memory"} {
		t.Run(backend, func(t *testing.T) {
			f := newSubscriptionCatalog(t)
			if backend == "postgres" {
				durableSubscriptionClock(t, f)
			}
			_, e := deferredSubscriptionClosure(t, f)
			f.submit(t, e)
			rows, err := f.d.outbox.ClaimDue(t.Context(), f.clock.Now(), 1)
			if err != nil || len(rows) != 1 || rows[0].Event != "finding_resolved" {
				t.Fatalf("old closure was not first at 22:05: rows=%d error=%v", len(rows), err)
			}
			restartChannelClock(t, f)
			if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 1 {
				t.Fatalf("second worker overtook the leased closure: %+v", got)
			}
			f.sink.failNext = true
			if got := f.d.attempt(t.Context(), rows[0], f.clock.Now()); got != "pending" {
				t.Fatalf("closure failed without retaining a retry: %s", got)
			}
			f.clock.Advance(outboxBackoff(1) - time.Second)
			if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 2 {
				t.Fatalf("critical bypassed the close retry deadline: %+v", got)
			}
			f.clock.Advance(time.Second)
			for range 2 {
				f.drain(t)
			}
			if f.sink.callCount() != 4 || !f.sink.calls[1].Event.Resolve ||
				!f.sink.calls[2].Event.Resolve || f.sink.calls[3].Event.Resolve ||
				f.sink.calls[3].Event.Severity != "critical" {
				t.Fatalf("wrong close and reopen order across retry: %+v", f.sink.calls)
			}
		})
	}
}
