package rca

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

// Use the real event loop and timers with virtual time, including nudge and
// deadline coalescing. Advance a full 60 seconds without a wall-clock sleep.
func TestLockTickerMeetsTheWaitThresholdAndCoalescesRegularTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		obs := analyzer.NewLockChainObserver(time.Minute)
		ticker := NewLockChainTicker(testEngine(), nil, nil, time.Minute, noopTestLog)
		ticker.WatchWaits(obs)
		// Wait observes earlier work. Virtual time alone does not order a
		// read of this log before the next callback writes to it.
		var mu sync.Mutex
		var events []time.Time
		snapshot := func() []time.Time {
			mu.Lock()
			defer mu.Unlock()
			return append([]time.Time(nil), events...)
		}
		ticker.tick = func(context.Context) error {
			mu.Lock()
			events = append(events, time.Now())
			mu.Unlock()
			obs.Record(nil)
			return nil
		}
		go ticker.Run(ctx)
		synctest.Wait()
		start := time.Now().Add(-time.Second)
		obs.Record([]analyzer.LockChain{{OldestWaitSince: start, TotalBlocked: 4}})
		time.Sleep(59*time.Second - time.Nanosecond)
		synctest.Wait()
		if ticks := snapshot(); len(ticks) != 0 {
			t.Fatal("an early wake is not an alert", ticks)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if ticks := snapshot(); len(ticks) != 1 || ticks[0].Sub(start) != time.Minute {
			t.Fatal("missed the first whole minute", ticks)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if ticks := snapshot(); len(ticks) != 1 {
			t.Fatal("duplicate graph probe at the regular interval", ticks)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if ticks := snapshot(); len(ticks) != 2 || ticks[1].Sub(ticks[0]) != 61*time.Second {
			t.Fatal("did not resume the configured watch", ticks)
		}
	})
}

func TestLockTickerCancelsClearedWaitAndDoesNotSpinOnFailedProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		obs := analyzer.NewLockChainObserver(time.Hour)
		ticker := NewLockChainTicker(testEngine(), nil, nil, time.Hour, noopTestLog)
		ticker.WatchWaits(obs)
		var count atomic.Int32
		ticker.tick = func(context.Context) error {
			if count.Add(1) > 1 {
				cancel()
			}
			return context.DeadlineExceeded
		}
		go ticker.Run(ctx)
		synctest.Wait()
		pending := func() {
			obs.Record([]analyzer.LockChain{{OldestWaitSince: time.Now(), TotalBlocked: 2}})
			synctest.Wait()
		}
		pending()
		time.Sleep(50 * time.Second)
		obs.Record(nil)
		synctest.Wait()
		time.Sleep(11 * time.Second)
		if count.Load() != 0 {
			t.Fatal("probed a cleared wait")
		}
		pending()
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if got := count.Load(); got != 1 {
			t.Fatalf("got %d checks after a failed live read", got)
		}
	})
}
