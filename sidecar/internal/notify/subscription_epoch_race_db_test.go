package notify

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/subfixture"
)

// Pause a real delivery after it reads the subscriber and before it can
// change the control state. A second submission may complete in that gap.
type pausedDelivery struct {
	OutboxStore
	entered chan struct{}
	release chan struct{}
	used    atomic.Bool
}

func (s *pausedDelivery) Schedule(ctx context.Context, key StateKey,
	fn func(*NotifyState) ScheduleStep) (bool, error) {
	if s.used.CompareAndSwap(false, true) {
		close(s.entered)
		select {
		case <-s.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return s.OutboxStore.Schedule(ctx, key, fn)
}

func TestSignalDeliveryResetDuringClaim(t *testing.T) {
	f := newSubscriptionCatalog(t)
	subfixture.PrimeSubscriptionReset(t, f.db, subscriptionOID(f.key))
	var major int
	const version = "SELECT current_setting('server_version_num')::int/10000"
	if err := f.db.QueryRow(t.Context(), version).Scan(&major); err != nil {
		t.Fatal(err)
	}
	if major == 14 {
		const absent = "SELECT to_regclass('pg_catalog.pg_stat_subscription_stats') IS NULL"
		var ok bool
		if err := f.db.QueryRow(t.Context(), absent).Scan(&ok); err != nil || !ok {
			t.Fatalf("PG14 statistics view absence: %v, %v", ok, err)
		}
		return
	}
	f.submit(t, f.open())
	oid := subscriptionOID(f.key)
	const reset = "SELECT pg_catalog.pg_stat_reset_subscription_stats($1)"
	if _, err := f.db.Exec(t.Context(), reset, oid); err != nil {
		t.Fatal(err)
	}
	runBeforeGuard(t, f)
	f.clock.Advance(30 * time.Second)
	if got := f.drain(t); got.Sent != 1 || got.Failed+got.Cancelled+got.Retried != 0 {
		t.Fatalf("lost the new observation: %+v", got)
	}
	if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 1 {
		t.Fatalf("expected just one critical opening, got %+v, calls %d", got, f.sink.callCount())
	}
}

func runBeforeGuard(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	p := &pausedDelivery{OutboxStore: f.store, entered: make(chan struct{}),
		release: make(chan struct{})}
	f.d.UseOutbox(p)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan DrainResult, 1)
	go func() {
		got, err := f.d.DrainOutbox(ctx)
		if err != nil {
			t.Errorf("paused drain: %v", err)
		}
		done <- got
	}()
	select {
	case <-p.entered:
	case <-ctx.Done():
		t.Fatal("worker never reached the lock")
	}
	f.change(t, `UPDATE sage.findings SET last_seen=clock_timestamp(),
		detail=detail || jsonb_build_object('read_at',clock_timestamp(),'stats_reset',
			(SELECT stats_reset FROM pg_catalog.pg_stat_subscription_stats
			 WHERE subid=substring($1::text FROM '[0-9]+$')::oid))
		WHERE object_identifier=$1`)
	receipt, err := f.d.Submit(ctx, f.open())
	close(p.release)
	got := <-done
	if err != nil || receipt.Suppressed != 1 || receipt.Enqueued != 0 {
		t.Fatalf("a second opening should see the active channel: %+v, %v", receipt, err)
	}
	if got.Retried != 1 || got.Sent+got.Cancelled+got.Failed != 0 || f.sink.callCount() != 0 {
		t.Errorf("worker dropped the opening during renewal: %+v", got)
	}
}
