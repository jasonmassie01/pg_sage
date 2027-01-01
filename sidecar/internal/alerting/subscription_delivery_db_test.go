package alerting

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// This delivery uses the opt-in legacy manager, separate from the shared outbox.
// Its serial Manager is exercised against the PostgreSQL store. The transport
// only records calls. Concurrent dispatch is covered by the outbox suite.
func TestSignalDeliveryLegacyRetired(t *testing.T) {
	pool := alertTestPool(t)
	sink := &scriptedChannel{}
	routes := map[string][]Channel{"critical": {sink}}
	m := New(pool, ManagerConfig{DatabaseName: "orders"}, routes, noop)
	id := insertAlertFinding(t, pool, "critical", "retired")
	const key = "subscription_errors:subscription-oid:47"
	_, err := pool.Exec(t.Context(), `UPDATE sage.findings
		SET category='subscription_errors', object_identifier='subscription-oid:47',
		    object_type='subscription', title='Historical name', status='resolved',
		    detail='{"resolution":"identity_retired"}'::jsonb, resolved_at=now(),
		    recommendation='ALTER SUBSCRIPTION astra_old ENABLE'
		WHERE id=$1`, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), insertAlertLog,
		id, "critical", sink.Name(), key, "sent", ""); err != nil {
		t.Fatal(err)
	}
	m.sendResolutions(t.Context())
	m.sendResolutions(t.Context())
	var calls int
	for _, a := range sink.alerts {
		if len(a.Findings) == 1 && a.Findings[0].ID == id {
			checkLegacyRetirement(t, a, "orders:"+key)
			calls++
		}
	}
	if calls != 1 {
		t.Errorf("legacy retirement sends=%d, want exactly one", calls)
	}
	wantStatuses(t, "retired", channelStatuses(t, pool, id, sink.Name()), "sent", "resolved")
}

func checkLegacyRetirement(t *testing.T, a Alert, key string) {
	t.Helper()
	raw, err := json.Marshal(a)
	if err != nil || !a.Resolved || !strings.Contains(string(raw), "identity_retired") ||
		strings.Contains(string(raw), "ALTER SUBSCRIPTION") {
		t.Errorf("legacy webhook lost its retirement or retained stale advice: %s %v", raw, err)
	}
	slack, err := new(SlackChannel).buildPayload(a)
	if err != nil || strings.Contains(string(slack), "resolved") ||
		!strings.Contains(string(slack), "unverified") || strings.Contains(string(slack), "ALTER") {
		t.Errorf("Slack claimed recovery or advised an old command: %s %v", slack, err)
	}
	pd, err := new(PagerDutyChannel).buildPayload(a)
	if err != nil {
		t.Fatal(err)
	}
	if got := decodePD(t, pd); got.DedupKey != key || got.EventAction != "resolve" ||
		!strings.Contains(string(pd), "unverified") {
		t.Errorf("PagerDuty closure did not explain uncertainty on the same key: %s", pd)
	}
}

func TestSignalDeliveryLegacyPending(t *testing.T) {
	p := alertTestPool(t)
	const sub = `CREATE SUBSCRIPTION astra_legacy CONNECTION ''
		PUBLICATION astra_unused WITH (connect=false, create_slot=false, enabled=false,
		copy_data=false, slot_name=NONE)`
	if _, err := p.Exec(t.Context(), sub); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := p.Exec(ctx, "DROP SUBSCRIPTION astra_legacy"); err != nil {
			t.Errorf("remove legacy fixture: %v", err)
		}
	})
	id := insertAlertFinding(t, p, "critical", "old")
	const gap = `UPDATE sage.findings f SET category='subscription_errors',
		title='Subscription astra_legacy stopped', object_type='subscription',
		object_identifier='subscription-oid:'||s.oid::text,
		detail=jsonb_build_object('subscription_oid',s.oid::bigint,
			'subscription', s.subname, 'evidence_pending',true)
		FROM pg_catalog.pg_subscription s WHERE s.subname='astra_legacy' AND f.id=$1
		AND s.subdbid=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())
		RETURNING object_identifier`
	var obj string
	if err := p.QueryRow(t.Context(), gap, id).Scan(&obj); err != nil {
		t.Fatal(err)
	}
	sink := &scriptedChannel{}
	key := FormatDedupKey("subscription_errors", obj)
	if _, err := p.Exec(t.Context(), insertAlertLog,
		id, "critical", sink.Name(), key, "error", "fixture"); err != nil {
		t.Fatal(err)
	}
	m := New(p, ManagerConfig{}, map[string][]Channel{"critical": {sink}}, noop)
	fx := &resolveFixture{pool: p, manager: m, finding: id}
	fx.evaluate(t, 1)
	if sink.sentFor(id) != 0 {
		t.Error("retried legacy alert during a gap")
	}
	recheckLegacyReading(t, fx, sink)
}

func recheckLegacyReading(t *testing.T, fx *resolveFixture, sink *scriptedChannel) {
	t.Helper()
	if _, err := fx.pool.Exec(t.Context(), `UPDATE sage.findings SET last_seen=now()
		WHERE id=$1`, fx.finding); err != nil {
		t.Fatal(err)
	}
	fx.evaluate(t, 1)
	if sink.sentFor(fx.finding) != 0 {
		t.Error("sent a fresh notification from a held finding")
	}
	if _, err := fx.pool.Exec(t.Context(), `UPDATE sage.findings
		SET detail=detail-'evidence_pending',last_seen=now() WHERE id=$1`, fx.finding); err != nil {
		t.Fatal(err)
	}
	fx.evaluate(t, 2)
	if sink.sentFor(fx.finding) != 1 {
		t.Errorf("expected one verified send, got %d", sink.sentFor(fx.finding))
	}
	wantStatuses(t, "verified", channelStatuses(t, fx.pool, fx.finding, sink.Name()), "error", "sent")
}
