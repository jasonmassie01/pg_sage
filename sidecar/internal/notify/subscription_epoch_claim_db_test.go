package notify

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/subfixture"
)

// Keep the old worker and its control-store connection path independent of the
// submitting dispatcher. Both use real advisory locks and persisted leases.
func resetClaimDispatcher(t *testing.T, f *subscriptionCatalog) *Dispatcher {
	t.Helper()
	store := NewPoolStore(f.db, nil)
	d := NewDispatcherWithStore(store, func(string, string, ...any) {})
	d.now = f.clock.Now
	d.UseOutbox(store)
	d.RegisterSender(f.sink)
	d.SetAlertPolicy(testPolicy(t, "", ""))
	d.BindSubscriptionFindings(t.Context(), "orders", f.db)
	return d
}

func TestSignalDeliveryResetDuringPostgresClaim(t *testing.T) {
	f := newSubscriptionCatalog(t)
	subfixture.PrimeSubscriptionReset(t, f.db, subscriptionOID(f.key))
	var major int
	var hasStats bool
	const version = `SELECT current_setting('server_version_num')::int/10000,
        to_regclass('pg_catalog.pg_stat_subscription_stats') IS NOT NULL`
	err := f.db.QueryRow(t.Context(), version).Scan(&major, &hasStats)
	if err != nil || major < 14 || hasStats != (major >= 15) {
		t.Fatalf("subscription counters on PG%d: available=%v, error=%v", major, hasStats, err)
	}
	if major == 14 {
		return
	} // The statistics view does not exist on PG14.
	durableSubscriptionClock(t, f)
	f.change(t, `UPDATE sage.findings SET detail=detail ||
        jsonb_build_object('read_at',clock_timestamp()) WHERE object_identifier=$1`)
	e := f.open()
	identifySubscriptionEpisode(t, f, e)
	f.submit(t, e)
	oid := subscriptionOID(f.key)
	const reset = "SELECT pg_catalog.pg_stat_reset_subscription_stats($1)"
	if _, err := f.db.Exec(t.Context(), reset, oid); err != nil {
		t.Fatalf("reset disconnected subscriber: %v", err)
	}
	var newer bool
	const changed = `SELECT s.stats_reset > (f.detail->>'read_at')::timestamptz
        FROM sage.findings f JOIN pg_catalog.pg_stat_subscription_stats s ON s.subid=$1
        WHERE f.object_identifier=$2 AND f.status='open'`
	if err := f.db.QueryRow(t.Context(), changed, oid, f.key).Scan(&newer); err != nil || !newer {
		t.Fatalf("reset did not follow the queued observation: newer=%v, error=%v", newer, err)
	}
	id := refreshDuringPostgresClaim(t, f, e)
	checkResetClaimRetry(t, f, e, id)
}

func refreshDuringPostgresClaim(t *testing.T, f *subscriptionCatalog, e Event) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	p := &pausedDelivery{OutboxStore: f.d.outbox, entered: make(chan struct{}),
		release: make(chan struct{})}
	worker := f.d
	worker.UseOutbox(p)
	type result struct {
		drain DrainResult
		err   error
	}
	done := make(chan result, 1)
	go func() {
		got, err := worker.DrainOutbox(ctx)
		done <- result{got, err}
	}()
	select {
	case <-p.entered:
	case early := <-done:
		t.Fatalf("worker finished without checking the source: %+v", early)
	case <-ctx.Done():
		t.Fatal("worker never reached the state lock")
	}
	var id int64
	const claim = `SELECT id FROM sage.notification_outbox
        WHERE database='orders' AND dedup_key=$1 AND status='sending' AND attempts=0
        AND claimed_until>$2 AND payload#>>'{data,finding_id}'=$3`
	err := f.db.QueryRow(ctx, claim, e.DedupKey, f.clock.Now(), e.Data["finding_id"]).Scan(&id)
	if err != nil || id == 0 {
		t.Fatalf("missing durable lease: id=%d error=%v", id, err)
	}
	renewClaimedSubscription(t, f, e)
	close(p.release)
	select {
	case got := <-done:
		if got.err != nil || got.drain != (DrainResult{Retried: 1}) || f.sink.callCount() != 0 {
			t.Errorf("worker discarded or delivered the old observation: %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("worker did not release the control claim")
	}
	return id
}

func renewClaimedSubscription(t *testing.T, f *subscriptionCatalog, e Event) {
	t.Helper()
	f.change(t, `UPDATE sage.findings SET title='Fresh counter evidence',
        last_seen=clock_timestamp(),detail=detail || jsonb_build_object(
        'read_at',clock_timestamp(),'stats_reset',
        (SELECT stats_reset FROM pg_catalog.pg_stat_subscription_stats
         WHERE subid=substring($1::text FROM '[0-9]+$')::oid))
        WHERE object_identifier=$1`)
	peer := resetClaimDispatcher(t, f)
	receipt, err := peer.Submit(t.Context(), e)
	if err != nil || receipt != (DispatchResult{Suppressed: 1}) {
		t.Fatalf("second dispatcher failed to recognize the open channel: %+v %v", receipt, err)
	}
	got, err := peer.DrainOutbox(t.Context())
	if err != nil || got != (DrainResult{}) || f.sink.callCount() != 0 {
		t.Fatalf("another dispatcher took the outstanding claim: %+v %v", got, err)
	}
}

func checkResetClaimRetry(t *testing.T, f *subscriptionCatalog, e Event, id int64) {
	t.Helper()
	const held = `SELECT count(*),bool_and(o.id=$2 AND o.status='pending' AND o.attempts=0
        AND o.claimed_until IS NULL AND o.next_attempt_at=$3 AND s.open
        AND s.payload#>>'{data,finding_id}'=$4)
        FROM sage.notification_outbox o JOIN sage.notification_state s
        USING(database,dedup_key,channel_id) WHERE o.database='orders' AND o.dedup_key=$1`
	var count int
	var retained bool
	due := f.clock.Now().Add(30 * time.Second)
	err := f.db.QueryRow(t.Context(), held, e.DedupKey, id, due, e.Data["finding_id"]).
		Scan(&count, &retained)
	if err != nil || count != 1 || !retained {
		t.Errorf("expected one held lease: rows=%d retained=%v error=%v", count, retained, err)
	}
	f.d = resetClaimDispatcher(t, f)
	f.clock.Advance(29 * time.Second)
	if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 0 {
		t.Fatalf("sent before the evidence retry was due: %+v", got)
	}
	f.clock.Advance(time.Second)
	if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != 1 {
		t.Fatalf("fresh evidence did not produce one opening: %+v calls=%d", got, f.sink.callCount())
	}
	sent := f.sink.calls[0].Event
	if sent.Resolve || sent.Data["reminder"] == true || sent.Severity != "critical" ||
		sent.DedupKey != e.DedupKey || !strings.Contains(sent.Subject, "Fresh counter evidence") {
		t.Fatalf("wrong finding or stale page: %+v", sent)
	}
	f.d = resetClaimDispatcher(t, f)
	if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 1 {
		t.Fatalf("duplicate delivery after restart: %+v", got)
	}
}
