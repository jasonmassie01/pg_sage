package notify

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/testsupport/subfixture"
)

// Claim the real opening, then hold the same control advisory lock used
// by Schedule. A source update during this wait must affect the first send.
func TestDeliveryJoinSourceWait(t *testing.T) {
	for _, mode := range []string{"reset", "resolved", "fresh", "binding", "lease", "age"} {
		t.Run(mode, func(t *testing.T) {
			f := leaseCatalog(t, "postgres")
			if mode == "reset" && !joinHasCounters(t, f) {
				return // PG14 has no statistics view. It exercises the other five cases.
			}
			if mode == "reset" {
				subfixture.PrimeSubscriptionReset(t, f.db, subscriptionOID(f.key))
			}
			f.change(t, `UPDATE sage.findings SET detail=detail ||
				jsonb_build_object('read_at',clock_timestamp()) WHERE object_identifier=$1`)
			e := returnGuardOpening(t, f, false)
			if mode == "age" {
				f.clock.Advance(24*time.Hour - time.Second)
			}
			row := claimReturnOpening(t, f)
			got := joinWaitAttempt(t, f, row, mode)
			want := map[string]string{
				"reset": "pending", "resolved": "cancelled", "fresh": "sent",
				"binding": "pending", "lease": "cancelled", "age": "cancelled",
			}
			if got != want[mode] || (mode != "fresh" && f.sink.callCount() != 0) {
				t.Fatalf("after %s: status %q calls %d", mode, got, f.sink.callCount())
			}
			checkJoinSourceResult(t, f, row, e, mode)
		})
	}
}

func joinHasCounters(t *testing.T, f *subscriptionCatalog) bool {
	t.Helper()
	var major int
	var has bool
	const query = `SELECT current_setting('server_version_num')::int/10000,
		to_regclass('pg_catalog.pg_stat_subscription_stats') IS NOT NULL`
	err := f.db.QueryRow(t.Context(), query).Scan(&major, &has)
	if err != nil || major < 14 || has != (major >= 15) {
		t.Fatalf("unexpected subscription counters on PG%d: %v, %v", major, has, err)
	}
	return has
}

func joinWaitAttempt(t *testing.T, f *subscriptionCatalog, row OutboxEntry, mode string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tx, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin route delay: %v", err)
	}
	defer tx.Rollback(t.Context())
	key := StateKey{Database: row.Database, DedupKey: row.DedupKey, ChannelID: row.ChannelID}
	if err := lockState(ctx, tx, key); err != nil {
		t.Fatalf("hold control route: %v", err)
	}
	var ready atomic.Bool
	joinDuringRead(t, f, mode, &ready)
	done := make(chan string, 1)
	go func() { done <- f.d.attempt(ctx, row, f.clock.Now()) }()
	joinWaitForLock(t, ctx, tx, done)
	switch mode {
	case "reset":
		const reset = "SELECT pg_catalog.pg_stat_reset_subscription_stats($1)"
		_, err = tx.Exec(ctx, reset, subscriptionOID(f.key))
	case "resolved":
		_, err = tx.Exec(ctx, finishWarning, f.key)
	case "fresh":
		_, err = tx.Exec(ctx, `UPDATE sage.findings SET title='Post-lock sample'
			WHERE object_identifier=$1`, f.key)
	}
	if err != nil {
		t.Fatalf("update isolated source while blocked: %v", err)
	}
	ready.Store(true)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("release route: %v", err)
	}
	select {
	case status := <-done:
		return status
	case <-ctx.Done():
		t.Fatalf("route blocked past test timeout: %v", ctx.Err())
		return ""
	}
}

func joinWaitForLock(t *testing.T, ctx context.Context, tx pgx.Tx, done <-chan string) {
	t.Helper()
	const blocked = `SELECT EXISTS (SELECT FROM pg_catalog.pg_locks
		WHERE locktype='advisory' AND NOT granted
		AND pg_backend_pid()=ANY(pg_catalog.pg_blocking_pids(pid)))`
	for {
		var waiting bool
		if err := tx.QueryRow(ctx, blocked).Scan(&waiting); err != nil {
			t.Fatalf("check route waiter: %v", err)
		}
		if waiting {
			return
		}
		select {
		case status := <-done:
			t.Fatalf("worker bypassed the locked route: %s", status)
		case <-ctx.Done():
			t.Fatal("worker did not wait for the control route")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// Sample time and binding at the end of the actual subscriber query, after
// the original route wait. The next owner sees a stable clock and source.
func joinDuringRead(t *testing.T, f *subscriptionCatalog, mode string, ready *atomic.Bool) {
	t.Helper()
	ctx := t.Context()
	f.d.BindSubscriptionMonitor(ctx, "orders", f.db, func() time.Duration {
		if ready.CompareAndSwap(true, false) {
			switch mode {
			case "binding":
				f.d.BindSubscriptionFindings(ctx, "orders", f.db)
			case "lease":
				f.clock.Advance(outboxLease)
			case "age":
				f.clock.Advance(time.Second)
			}
		}
		return 0
	})
}

func checkJoinSourceResult(t *testing.T, f *subscriptionCatalog,
	row OutboxEntry, e Event, mode string,
) {
	t.Helper()
	switch mode {
	case "resolved", "age":
		checkReturnRows(t, f, row, "cancelled", 1)
		f.clock.Advance(time.Minute)
		requireReturnDrain(t, f, DrainResult{}, 0)
	case "fresh":
		checkReturnRows(t, f, row, "sent", 1)
		if f.sink.callCount() != 1 || !strings.Contains(f.sink.calls[0].Event.Subject,
			"Post-lock sample") {
			t.Fatal("sent the title that was stale by the time the route became available")
		}
	case "lease":
		requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
		checkReturnRows(t, f, row, "sent", 1)
	case "binding":
		checkReturnRows(t, f, row, "pending", 1)
		f.clock.Advance(29 * time.Second)
		requireReturnDrain(t, f, DrainResult{}, 0)
		f.clock.Advance(time.Second)
		requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
		checkReturnRows(t, f, row, "sent", 1)
	case "reset":
		f.change(t, `UPDATE sage.findings SET title='Fresh counter evidence',
			last_seen=clock_timestamp(),detail=detail || jsonb_build_object(
			'read_at',clock_timestamp(),'stats_reset',
			(SELECT stats_reset FROM pg_catalog.pg_stat_subscription_stats
			 WHERE subid=substring($1::text FROM '[0-9]+$')::oid))
			WHERE object_identifier=$1`)
		checkResetClaimRetry(t, f, e, row.ID)
	}
}
