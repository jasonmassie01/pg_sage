package notify

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A historical name can belong to several successive subscriptions.
// Keep the operator stop intact and separate from this OID's open finding.
func TestSignalSixthNameOnly(t *testing.T) {
	for _, mode := range []string{"indefinite", "active", "expired", "other", "review"} {
		t.Run(mode, func(t *testing.T) {
			f := newSubscriptionCatalog(t)
			if mode == "review" {
				f.change(t, `UPDATE sage.findings
					SET detail=detail || '{"legacy_suppression_review":true}'::jsonb
					WHERE object_identifier=$1`)
			} else {
				addLegacyNameStop(t, f, mode)
			}
			f.submit(t, f.open())
			got := f.drain(t)
			if mode == "other" || mode == "expired" {
				if got.Sent != 1 || f.sink.callCount() != 1 {
					t.Errorf("unrelated stop blocked delivery: %+v", got)
				}
				return
			}
			if got.Retried != 1 || f.sink.callCount() != 0 || f.store.Outbox()[0].Attempts != 0 {
				t.Fatalf("unresolved operator instruction reached transport: %+v", got)
			}
			f.reuseOldName(t)
			f.change(t, refreshedSubscription)
			f.clock.Advance(time.Minute)
			if mode == "review" {
				if got := f.drain(t); got.Retried != 1 || f.sink.callCount() != 0 {
					t.Fatalf("rename overrode pending owner review: %+v", got)
				}
				f.change(t, `UPDATE sage.findings SET detail=detail-'legacy_suppression_review',
					last_seen=now() WHERE object_identifier=$1`)
				f.clock.Advance(time.Minute)
			}
			if got := f.drain(t); got.Sent != 1 || f.sink.callCount() != 1 {
				t.Fatalf("lost the reviewed opening: %+v", got)
			}
			checkSubscriptionName(t, f.sink.calls[0].Event, f.open().DedupKey, false)
		})
	}
}

func addLegacyNameStop(t *testing.T, f *subscriptionCatalog, mode string) {
	t.Helper()
	var id int64
	err := f.db.QueryRow(t.Context(), `INSERT INTO sage.findings
		(category,severity,object_type,object_identifier,title,detail,status,suppressed_until)
		SELECT CASE WHEN $1::text='other' THEN 'subscription_lag' ELSE 'subscription_errors' END,
			'critical','subscription','subscription:astra_old','Earlier alert','{}','suppressed',
			CASE $1 WHEN 'active' THEN now()+interval '1 hour'
				WHEN 'expired' THEN now()-interval '1 hour' END
		RETURNING id`, mode).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tag, err := f.db.Exec(ctx, `DELETE FROM sage.findings WHERE id=$1
			AND object_identifier='subscription:astra_old' AND status='suppressed'`, id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Errorf("legacy operator decision changed or missing: %v %v", tag, err)
		}
	})
}

// Old dispatchers have no cadence binding. A two-minute-old finding is
// within the default horizon but stale for a thirty-second polling clock.
func TestSignalSixthCadence(t *testing.T) {
	f := newSubscriptionCatalog(t)
	if b, ok := any(f.d).(interface {
		BindSubscriptionSource(context.Context, string, *pgxpool.Pool, time.Duration)
	}); ok {
		b.BindSubscriptionSource(t.Context(), "orders", f.db, 30*time.Second)
	}
	f.change(t, `UPDATE sage.findings SET last_seen=now()-interval '2 minutes'
		WHERE object_identifier=$1`)
	f.submit(t, f.open())
	if got := f.drain(t); got.Retried != 1 || f.sink.callCount() != 0 {
		t.Fatalf("source cadence ignored: %+v", got)
	}
	f.change(t, `UPDATE sage.findings SET last_seen=now()-interval '20 seconds'
		WHERE object_identifier=$1`)
	f.clock.Advance(time.Minute)
	if got := f.drain(t); got.Sent != 1 || f.sink.callCount() != 1 {
		t.Fatalf("fresh source reading rejected: %+v", got)
	}
}
