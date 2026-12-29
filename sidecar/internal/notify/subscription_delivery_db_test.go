package notify

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// This disabled fixture has no publisher connection, slot or worker. Its
// catalog OID and the open finding are real. Transport stays in this process.
const createOfflineSubscription = `CREATE SUBSCRIPTION astra_old CONNECTION ''
	PUBLICATION astra_unused WITH (connect=false, create_slot=false, enabled=false,
	copy_data=false, slot_name=NONE)`

type subscriptionCatalog struct {
	*subscriptionDeliveryRig
	db      *pgxpool.Pool
	renamed bool
}

func newSubscriptionCatalog(t *testing.T) *subscriptionCatalog {
	t.Helper()
	p := connectTestDB(t)
	if _, err := p.Exec(t.Context(), createOfflineSubscription); err != nil {
		t.Fatalf("create disconnected subscription: %v", err)
	}
	f := &subscriptionCatalog{db: p}
	t.Cleanup(func() { f.cleanup(t) })
	const insert = `INSERT INTO sage.findings
		(category, severity, object_type, object_identifier, title, detail)
		SELECT 'subscription_errors','critical','subscription','subscription-oid:'||oid::text,
			'Subscription astra_old is disabled',
			jsonb_build_object('subscription_oid',oid::bigint, 'subscription',subname,
				'manual_sql','ALTER SUBSCRIPTION astra_old ENABLE','enabled',false)
		FROM pg_catalog.pg_subscription WHERE subname='astra_old'
		AND subdbid=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
		RETURNING object_identifier`
	var key string
	if err := p.QueryRow(t.Context(), insert).Scan(&key); err != nil {
		t.Fatalf("seed measured finding: %v", err)
	}
	f.subscriptionDeliveryRig = newSubscriptionDelivery(t, key)
	f.bind(t.Context(), "orders", p)
	return f
}

func (f *subscriptionCatalog) cleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if f.subscriptionDeliveryRig != nil {
		if _, err := f.db.Exec(ctx, `DELETE FROM sage.findings
			WHERE category IN ('subscription_errors','subscription_lag')
			  AND object_identifier=$1`, f.key); err != nil {
			t.Errorf("remove fixture finding: %v", err)
		}
	}
	if f.renamed {
		if _, err := f.db.Exec(ctx, "DROP SUBSCRIPTION astra_new"); err != nil {
			t.Errorf("remove renamed fixture: %v", err)
		}
	}
	if _, err := f.db.Exec(ctx, "DROP SUBSCRIPTION IF EXISTS astra_old"); err != nil {
		t.Errorf("remove original fixture: %v", err)
	}
}

func (f *subscriptionCatalog) change(t *testing.T, q string) {
	t.Helper()
	tag, err := f.db.Exec(t.Context(), q, f.key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change measured finding: %v, %v", tag, err)
	}
}

func (f *subscriptionCatalog) reuseOldName(t *testing.T) {
	t.Helper()
	const rename = "ALTER SUBSCRIPTION astra_old RENAME TO astra_new"
	if _, err := f.db.Exec(t.Context(), rename); err != nil {
		t.Fatal(err)
	}
	f.renamed = true
	if _, err := f.db.Exec(t.Context(), createOfflineSubscription); err != nil {
		t.Fatal(err)
	}
}

const refreshedSubscription = `UPDATE sage.findings
	SET title='Subscription astra_new is disabled',
	    detail=(detail - 'evidence_pending') || '{"subscription":"astra_new"}'::jsonb
	WHERE object_identifier=$1`

func checkSubscriptionName(t *testing.T, e Event, key string, reminder bool) {
	t.Helper()
	raw, err := encodeEvent(e)
	repeat, _ := e.Data["reminder"].(bool)
	if err != nil || e.Resolve || e.DedupKey != key || repeat != reminder ||
		!strings.Contains(e.Subject, "astra_new") || e.Card == nil ||
		!strings.Contains(e.Card.Title, "astra_new") || strings.Contains(string(raw), "astra_old") ||
		strings.Contains(string(raw), "ALTER SUBSCRIPTION") {
		t.Errorf("wrong identity, unsafe detail or stale reminder: %s, %v", raw, err)
	}
}

func TestSignalDeliveryRename(t *testing.T) {
	f := newSubscriptionCatalog(t)
	f.sink.failNext = true
	e := f.open()
	f.submit(t, e)
	if got := f.drain(t); got.Retried != 1 {
		t.Fatalf("expected the opening to be waiting for retry: %+v", got)
	}
	f.reuseOldName(t)
	f.change(t, refreshedSubscription)
	f.clock.Advance(outboxBackoff(1))
	if got := f.drain(t); got.Sent != 1 || got.Reminders != 0 {
		t.Fatalf("did not deliver exactly one opening retry: %+v", got)
	}
	checkSubscriptionName(t, f.sink.calls[1].Event, e.DedupKey, false)
	f.clock.Advance(4*time.Hour - outboxBackoff(1) - time.Second)
	if got := f.drain(t); got != (DrainResult{}) {
		t.Fatalf("sent a repeat too early: %+v", got)
	}
	f.clock.Advance(time.Second)
	if got := f.drain(t); got.Sent != 1 || got.Reminders != 1 {
		t.Fatalf("lost the reminder at the four-hour boundary: %+v", got)
	}
	checkSubscriptionName(t, f.sink.calls[2].Event, e.DedupKey, true)
	if st := f.store.States()[0]; st.FirstSentAt != stateT0 || st.Reminders != 1 {
		t.Errorf("changed the original alert's timing: %+v", st)
	}
}

func TestSignalDeliveryPauseAndResume(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"gap", `UPDATE sage.findings SET detail=detail || '{"evidence_pending":true}'::jsonb
			WHERE object_identifier=$1`},
		{"suppression", `UPDATE sage.findings SET status='suppressed' WHERE object_identifier=$1`},
		{"bad-oid", `UPDATE sage.findings SET detail=detail || '{"subscription_oid":0}'::jsonb
			WHERE object_identifier=$1`},
		{"bad-evidence", `UPDATE sage.findings SET detail=detail || '{"evidence_pending":"?"}'::jsonb
			WHERE object_identifier=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSubscriptionCatalog(t)
			e := f.open()
			f.submit(t, e)
			if got := f.drain(t); got.Sent != 1 {
				t.Fatalf("lost the verified opening: %+v", got)
			}
			f.change(t, tc.change)
			f.clock.Advance(4 * time.Hour)
			if got := f.drain(t); got.Sent != 0 || f.sink.callCount() != 1 {
				t.Errorf("repeated without affirmative evidence: %+v", got)
			}
			f.reuseOldName(t)
			f.change(t, `UPDATE sage.findings SET status='open',
				detail=(detail - 'evidence_pending') || jsonb_build_object(
					'subscription_oid', split_part(object_identifier,':',2)::bigint)
				WHERE object_identifier=$1`)
			f.change(t, refreshedSubscription)
			f.clock.Advance(4 * time.Hour)
			if got := f.drain(t); got.Sent != 1 {
				t.Fatalf("did not resume after a verified fresh reading: %+v", got)
			}
			checkSubscriptionName(t, f.sink.calls[f.sink.callCount()-1].Event, e.DedupKey, true)
		})
	}
}

func TestSignalDeliveryCatalogAndSuppression(t *testing.T) {
	for _, tc := range []string{"rename-before-reading", "suppressed-duplicate", "lag-gap"} {
		t.Run(tc, func(t *testing.T) {
			f := newSubscriptionCatalog(t)
			e := f.open()
			if tc == "lag-gap" {
				f.change(t, `UPDATE sage.findings SET category='subscription_lag', severity='warning'
					WHERE object_identifier=$1`)
				e = FindingOpenedEvent("astra_old", "", "orders", "subscription_lag", f.key, "warning")
			}
			f.submit(t, e)
			switch tc {
			case "rename-before-reading":
				f.reuseOldName(t)
			case "suppressed-duplicate":
				f.change(t, `INSERT INTO sage.findings
					(category,severity,object_type,object_identifier,title,detail,status)
					SELECT category,severity,object_type,object_identifier,title,detail,'suppressed'
					FROM sage.findings WHERE object_identifier=$1`)
			case "lag-gap":
				f.change(t, `UPDATE sage.findings SET detail=detail || '{"evidence_pending":true}'::jsonb
					WHERE object_identifier=$1`)
			}
			if got := f.drain(t); got.Sent != 0 || f.sink.callCount() != 0 {
				t.Fatalf("stale pending trigger reached transport: %+v", got)
			}
		})
	}
}

func TestSignalDeliveryBindingLifetime(t *testing.T) {
	f := newSubscriptionCatalog(t)
	old, stop := context.WithCancel(t.Context())
	f.bind(old, "orders", f.db)
	f.bind(t.Context(), "billing", f.db)
	stop()
	e := f.open()
	f.submit(t, e)
	if got := f.drain(t); got.Sent != 0 || f.store.Outbox()[0].Attempts != 0 {
		t.Fatalf("a cancelled or neighboring database authorized a trigger: %+v", got)
	}
	f.bind(t.Context(), "orders", f.db)
	f.clock.Advance(time.Minute)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if _, err := f.d.DrainOutbox(t.Context()); err != nil {
				t.Errorf("concurrent drain: %v", err)
			}
		})
	}
	wg.Wait()
	if f.sink.callCount() != 1 || f.sink.calls[0].Event.DedupKey != e.DedupKey ||
		f.store.Outbox()[0].Status != "sent" {
		t.Fatalf("expected one delivery after registration, got %+v", f.store.Outbox())
	}
}

func TestSignalDeliveryPersistedRetryAndClose(t *testing.T) {
	f := newSubscriptionCatalog(t)
	id := insertTestChannel(t, f.db, "astra-local-close", "teams", nil, true)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, q := range []string{
			"DELETE FROM sage.notification_log WHERE channel_id=$1",
			"DELETE FROM sage.notification_channels WHERE id=$1",
		} {
			if _, err := f.db.Exec(ctx, q, id); err != nil {
				t.Errorf("remove local notification data: %v", err)
			}
		}
	})
	insertTestRule(t, f.db, id, "finding_opened", "info", true)
	restart := func() {
		store := NewPoolStore(f.db, nil)
		f.d = NewDispatcherWithStore(store, func(string, string, ...any) {})
		f.d.now = f.clock.Now
		f.d.RegisterSender(f.sink)
		f.d.UseOutbox(store)
		f.bind(t.Context(), "orders", f.db)
	}
	restart()
	f.sink.failNext = true
	e := f.open()
	f.submit(t, e)
	if got := f.drain(t); got.Retried != 1 {
		t.Fatalf("opening did not enter durable retry: %+v", got)
	}
	restart()
	f.submit(t, retiredSubscriptionAlert(e))
	if got := f.drain(t); got.Sent != 1 || f.sink.callCount() != 2 {
		t.Fatalf("expected one durable close: %+v", got)
	}
	checkRetiredSubscription(t, e, f.sink.calls[1].Event)
	var count int
	err := f.db.QueryRow(t.Context(), `SELECT count(*) FROM sage.notification_outbox
		WHERE channel_id=$1 AND status='cancelled' AND attempts=1`, id).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("waiting opening count cancelled=%d, %v", count, err)
	}
}
