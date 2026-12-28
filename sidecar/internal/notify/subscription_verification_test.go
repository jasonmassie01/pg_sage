package notify

import (
	"context"
	"testing"
	"time"
)

// These tests use a real, disabled, disconnected fixture, simulated outbox
// time and the monitored PostgreSQL clock. No real publisher or transport.
func TestSignalSixthEvidenceAge(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"stale", `UPDATE sage.findings SET last_seen=now()-interval '20 minutes'
		    WHERE object_identifier=$1`},
		{"future", `UPDATE sage.findings SET last_seen=now()+interval '1 hour'
		    WHERE object_identifier=$1`},
		{"stale-read", `UPDATE sage.findings SET detail=detail ||
		    jsonb_build_object('read_at',now()-interval '21 minutes')
		    WHERE object_identifier=$1`},
		{"future-read", `UPDATE sage.findings SET detail=detail ||
		    jsonb_build_object('read_at',now()+interval '1 day')
		    WHERE object_identifier=$1`},
		{"bad-read", `UPDATE sage.findings SET detail=detail || '{"read_at":"?"}'::jsonb
		    WHERE object_identifier=$1`},
		{"null-read", `UPDATE sage.findings SET detail=detail || '{"read_at":null}'::jsonb
		    WHERE object_identifier=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSubscriptionCatalog(t)
			f.submit(t, f.open())
			f.change(t, tc.sql)
			if got := f.drain(t); got.Retried != 1 || f.sink.callCount() != 0 ||
				f.store.Outbox()[0].Attempts != 0 {
				t.Fatalf("aged or malformed reading authorized an alert: %+v", got)
			}
			f.change(t, `UPDATE sage.findings SET last_seen=now(),
				detail=detail || jsonb_build_object('read_at',now())
				WHERE object_identifier=$1`)
			f.clock.Advance(30 * time.Second)
			if got := f.drain(t); got.Sent != 1 || f.sink.callCount() != 1 ||
				f.sink.calls[0].Event.Data["reminder"] == true {
				t.Fatalf("lost the verified opening: %+v", got)
			}
		})
	}
}

func TestSignalSixthStaleReminder(t *testing.T) {
	f := newSubscriptionCatalog(t)
	f.submit(t, f.open())
	if got := f.drain(t); got.Sent != 1 {
		t.Fatalf("lost the initial trigger: %+v", got)
	}
	f.change(t, `UPDATE sage.findings SET last_seen=now()-interval '1 day'
		WHERE object_identifier=$1`)
	f.clock.Advance(4 * time.Hour)
	if got := f.drain(t); got.Cancelled != 1 || got.Retried != 0 || f.sink.callCount() != 1 {
		t.Fatalf("stale reminder escaped or remained pending: %+v", got)
	}
	f.change(t, `UPDATE sage.findings SET last_seen=now() WHERE object_identifier=$1`)
	f.clock.Advance(4 * time.Hour)
	if got := f.drain(t); got.Sent != 1 || f.sink.callCount() != 2 ||
		f.sink.calls[1].Event.Data["reminder"] != true {
		t.Fatalf("a valid new reminder was suppressed: %+v", got)
	}
}

func TestSignalSixthLagNoLongerEnabled(t *testing.T) {
	f := newSubscriptionCatalog(t)
	f.change(t, `UPDATE sage.findings SET category='subscription_lag', severity='warning',
		title='Subscription astra_old has no apply worker',
		detail=(detail-'enabled') || '{"worker_running":false}'::jsonb
		WHERE object_identifier=$1`)
	f.submit(t, FindingOpenedEvent("No apply worker", "", "orders",
		"subscription_lag", f.key, "warning"))
	if got := f.drain(t); got.Sent != 0 || got.Retried != 1 || f.sink.callCount() != 0 {
		t.Fatalf("disabled subscription authorized a no-worker page: %+v", got)
	}
}

func TestSignalSixthOpeningExpiry(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			f := newSubscriptionCatalog(t)
			if backend == "postgres" {
				durableSubscriptionClock(t, f)
			}
			dead, stop := context.WithCancel(t.Context())
			f.bind(dead, "orders", f.db)
			stop()
			f.submit(t, f.open())
			for _, step := range []time.Duration{0, 24*time.Hour - 30*time.Second} {
				f.clock.Advance(step)
				if got := f.drain(t); got.Retried != 1 || got.Reminders != 0 {
					t.Fatalf("lost hold before expiry: %+v", got)
				}
			}
			f.clock.Advance(30 * time.Second)
			if got := f.drain(t); got.Cancelled != 1 || got.Retried != 0 {
				t.Fatalf("opening retried beyond one day: %+v", got)
			}
			f.bind(t.Context(), "orders", f.db)
			f.clock.Advance(time.Minute)
			if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 0 {
				t.Fatalf("replayed the expired opening: %+v", got)
			}
		})
	}
}

func TestSignalSixthSuppressedAtTimeout(t *testing.T) {
	f := newSubscriptionCatalog(t)
	f.submit(t, f.open())
	f.change(t, `UPDATE sage.findings SET status='suppressed' WHERE object_identifier=$1`)
	// Block the suppression read in this isolated lab database until the
	// normal half-second recheck budget expires. Keep the parent context live.
	tx, err := f.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), "LOCK sage.findings IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	if got := f.drain(t); got.Retried != 1 || f.sink.callCount() != 0 ||
		f.store.Outbox()[0].Attempts != 0 {
		t.Fatalf("timeout bypassed suppression: %+v", got)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(30 * time.Second)
	if got := f.drain(t); got.Cancelled != 1 || f.sink.callCount() != 0 {
		t.Fatalf("verified suppression did not cancel the opening: %+v", got)
	}
}

// Claim and close are deliberately interleaved without a scheduler race.
// PostgreSQL enforces ordering between claims for the same route.
func TestSignalSixthCloseDuringClaim(t *testing.T) {
	for _, backend := range []string{"memory", "postgres"} {
		for _, scenario := range []string{"hold", "reopen", "expired-lease"} {
			if backend == "memory" && scenario == "expired-lease" {
				continue // The in-memory store has no lease expiry.
			}
			t.Run(backend+"-"+scenario, func(t *testing.T) {
				f := newSubscriptionCatalog(t)
				if backend == "postgres" {
					durableSubscriptionClock(t, f)
				}
				e := f.open()
				f.submit(t, e)
				rows, err := f.d.outbox.ClaimDue(t.Context(), f.clock.Now(), 1)
				if err != nil || len(rows) != 1 || rows[0].DedupKey != e.DedupKey {
					t.Fatalf("could not lease the opening: %+v %v", rows, err)
				}
				f.submit(t, retiredSubscriptionAlert(e))
				checkSubscriptionClaim(t, f, rows[0], scenario)
			})
		}
	}
}

func checkSubscriptionClaim(
	t *testing.T, f *subscriptionCatalog, row OutboxEntry, scenario string,
) {
	t.Helper()
	if scenario == "reopen" {
		f.clock.Advance(time.Hour)
		f.submit(t, f.open())
	} else {
		dead, stop := context.WithCancel(t.Context())
		f.bind(dead, "orders", f.db)
		stop()
	}
	if scenario == "expired-lease" {
		f.clock.Advance(outboxLease)
		f.drain(t)
	} else if got := f.d.attempt(t.Context(), row, f.clock.Now()); got != "cancelled" {
		t.Errorf("retired in-flight opening ended %q, want cancelled", got)
	}
	for range 3 {
		f.drain(t)
	}
	want := 1
	if scenario == "reopen" {
		want++
	}
	if f.sink.callCount() != want {
		t.Fatalf("missing close or duplicated trigger: got %d sends, want %d", f.sink.callCount(), want)
	}
	checkRetiredSubscription(t, f.open(), f.sink.calls[0].Event)
	if want == 2 && f.sink.calls[1].Event.Resolve {
		t.Error("the reopened episode lost its own opening")
	}
}

func TestSignalSixthEpisodeProof(t *testing.T) {
	for _, mode := range []string{"match", "other-id", "empty", "number", "other-creation"} {
		t.Run(mode, func(t *testing.T) {
			f := newSubscriptionCatalog(t)
			e := f.open()
			var id, next string
			var created time.Time
			err := f.db.QueryRow(t.Context(), `SELECT id::text, (id+1)::text, created_at
				FROM sage.findings WHERE object_identifier=$1`, f.key).Scan(&id, &next, &created)
			if err != nil {
				t.Fatal(err)
			}
			e.Data["finding_id"] = id
			e.Data["finding_created_at"] = created.UTC().Format(time.RFC3339Nano)
			switch mode {
			case "other-id":
				e.Data["finding_id"] = next
			case "empty":
				e.Data["finding_id"] = ""
			case "number":
				e.Data["finding_id"] = 42
			case "other-creation":
				e.Data["finding_created_at"] = created.Add(-time.Minute).UTC().Format(time.RFC3339Nano)
			}
			f.submit(t, e)
			got := f.drain(t)
			if mode == "match" {
				if got.Sent != 1 || f.sink.callCount() != 1 ||
					f.sink.calls[0].Event.DedupKey != e.DedupKey {
					t.Errorf("valid source generation rejected: %+v", got)
				}
			} else if got.Cancelled != 1 || f.sink.callCount() != 0 {
				t.Errorf("mismatched source generation accepted: %+v", got)
			}
		})
	}
}
