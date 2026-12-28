package alerting

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The legacy poll is serial. Expire just the read or journal call, leaving
// the manager context and all unrelated queries live. The pgx pool is a
// traced copy of the test connection. All successful statements use PostgreSQL.
type subscriptionFault struct {
	read, write atomic.Bool
}

func (f *subscriptionFault) TraceQueryStart(
	ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData,
) context.Context {
	read := strings.Contains(q.SQL, "pg_catalog.pg_subscription")
	write := strings.Contains(q.SQL, "INSERT INTO sage.alert_log")
	if read && f.read.Load() || write && f.write.Load() {
		expired, cancel := context.WithDeadline(ctx, time.Unix(0, 0))
		cancel()
		return expired
	}
	return ctx
}

func (*subscriptionFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func legacySubscription(
	t *testing.T, fault *subscriptionFault,
) (*resolveFixture, *scriptedChannel) {
	t.Helper()
	p := alertTestPool(t)
	const create = `CREATE SUBSCRIPTION astra_hold CONNECTION ''
		PUBLICATION astra_unused WITH (connect=false, create_slot=false, enabled=false,
		    copy_data=false, slot_name=NONE)`
	if _, err := p.Exec(t.Context(), create); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := p.Exec(ctx, "DROP SUBSCRIPTION astra_hold"); err != nil {
			t.Errorf("drop disconnected fixture: %v", err)
		}
	})
	cfg := p.Config().Copy()
	cfg.ConnConfig.Tracer = fault
	traced, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	sink := &scriptedChannel{}
	m := New(traced, ManagerConfig{}, map[string][]Channel{"critical": {sink}}, noop)
	m.lastCheck = dbNow(t, p).Add(-time.Second)
	id := insertAlertFinding(t, p, "critical", "legacy-recheck")
	tag, err := p.Exec(t.Context(), `UPDATE sage.findings f SET category='subscription_errors',
	    object_type='subscription',object_identifier='subscription-oid:'||s.oid::text,
	    title='Subscription astra_hold stopped',detail=jsonb_build_object(
	        'subscription_oid', s.oid::bigint, 'subscription', s.subname, 'enabled', false)
	    FROM pg_catalog.pg_subscription s WHERE s.subname='astra_hold' AND f.id=$1
	      AND s.subdbid=(SELECT oid FROM pg_database WHERE datname=current_database())`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed legacy subscription: %v %v", tag, err)
	}
	return &resolveFixture{pool: p, manager: m, finding: id}, sink
}

func TestSignalSixthLegacyFirstAttempt(t *testing.T) {
	for _, mode := range []string{"timeout", "evidence-gap", "stale"} {
		t.Run(mode, func(t *testing.T) {
			fault := &subscriptionFault{}
			fx, sink := legacySubscription(t, fault)
			fault.read.Store(mode == "timeout")
			_, err := fx.pool.Exec(t.Context(), `UPDATE sage.findings SET detail=detail ||
				jsonb_build_object('evidence_pending',$2::boolean,'read_at',
					CASE WHEN $3 THEN now()-interval '1 day' ELSE now() END)
				WHERE id=$1`, fx.finding, mode == "evidence-gap", mode == "stale")
			if err != nil {
				t.Fatal(err)
			}
			fx.evaluate(t, 2)
			if sink.sentFor(fx.finding) != 0 {
				t.Fatalf("unverified legacy opening delivered during %s", mode)
			}
			checkLegacyRetry(t, fx, sink, fault)
		})
	}
}

func checkLegacyRetry(
	t *testing.T, fx *resolveFixture, sink *scriptedChannel, fault *subscriptionFault,
) {
	t.Helper()
	var count int
	err := fx.pool.QueryRow(t.Context(), `SELECT count(*) FROM sage.alert_log
		WHERE finding_id=$1 AND status='deferred' AND error_message ILIKE '%subscription%'`,
		fx.finding).Scan(&count)
	if err != nil || count != 1 {
		t.Errorf("waiting for verification needs one durable explanation, got %d %v", count, err)
	}
	fault.read.Store(false)
	// Do not advance last_seen. Only a retained pending row can recover it.
	_, err = fx.pool.Exec(t.Context(), `UPDATE sage.findings SET detail=detail -
		'evidence_pending' || jsonb_build_object('read_at',now()) WHERE id=$1`, fx.finding)
	if err != nil {
		t.Fatal(err)
	}
	fx.evaluate(t, 2)
	if got := sink.sentFor(fx.finding); got != 1 {
		t.Fatalf("restored legacy deliveries=%d, want exactly one", got)
	}
	wantStatuses(t, "restored", channelStatuses(t, fx.pool, fx.finding, sink.Name()), "sent")
}

func TestSignalSixthLegacyJournalFailure(t *testing.T) {
	fault := &subscriptionFault{}
	fx, sink := legacySubscription(t, fault)
	fault.read.Store(true)
	fault.write.Store(true)
	start := fx.manager.lastCheck
	err := fx.manager.evaluate(t.Context())
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "subscription") ||
		!fx.manager.lastCheck.Equal(start) || sink.sentFor(fx.finding) != 0 {
		t.Errorf("failed deferred write lost the watermark or the cause: %v", err)
	}
	fault.read.Store(false)
	fault.write.Store(false)
	fx.evaluate(t, 2)
	if got := sink.sentFor(fx.finding); got != 1 {
		t.Errorf("restoration after a failed journal write delivered %d times", got)
	}
}

func TestSignalSixthLegacyEpisode(t *testing.T) {
	fx, sink := legacySubscription(t, &subscriptionFault{})
	m := fx.manager
	fresh, err := m.queryFindings(t.Context(), m.lastCheck)
	if err != nil {
		t.Fatal(err)
	}
	var old AlertFinding
	for _, f := range fresh {
		if f.ID == fx.finding {
			old = f
		}
	}
	if old.ID != fx.finding {
		t.Fatal("legacy poll missed the seeded generation")
	}
	markResolved(t, fx.pool, fx.finding, "now()")
	next := insertAlertFinding(t, fx.pool, "critical", "new-episode")
	tag, err := fx.pool.Exec(t.Context(), `UPDATE sage.findings n SET
		category=f.category,object_type=f.object_type,object_identifier=f.object_identifier,
		detail=f.detail,title='New failure' FROM sage.findings f WHERE f.id=$1 AND n.id=$2`,
		fx.finding, next)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed new episode: %v %v", tag, err)
	}
	m.dispatchGroup(t.Context(), "critical", []AlertFinding{old}, []Channel{sink})
	if sink.sentFor(old.ID) != 0 {
		t.Error("new episode authorized delivery of a resolved predecessor")
	}
	fx.evaluate(t, 2)
	if sink.sentFor(next) != 1 {
		t.Error("new episode lost its own trigger")
	}
}

func TestSignalSixthLegacyNameOnly(t *testing.T) {
	fx, sink := legacySubscription(t, &subscriptionFault{})
	id := insertAlertFinding(t, fx.pool, "critical", "legacy-stop")
	_, err := fx.pool.Exec(t.Context(), `UPDATE sage.findings
		SET category='subscription_errors',object_type='subscription',
		    object_identifier='subscription:astra_hold',status='suppressed'
		WHERE id=$1`, id)
	if err != nil {
		t.Fatal(err)
	}
	fx.evaluate(t, 2)
	if sink.sentFor(fx.finding) != 0 {
		t.Fatal("legacy engine bypassed an ambiguous operator silence")
	}
	_, err = fx.pool.Exec(t.Context(), `UPDATE sage.findings
		SET suppressed_until=now()-interval '1 minute' WHERE id=$1`, id)
	if err != nil {
		t.Fatal(err)
	}
	fx.evaluate(t, 2)
	if sink.sentFor(fx.finding) != 1 {
		t.Fatal("expired silence blocked a verified reading")
	}
	wantStatuses(t, "verified", channelStatuses(t, fx.pool, fx.finding, sink.Name()), "sent")
}
