package changeplan

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/notify"
)

func recoveryRoute(t *testing.T, pool *pgxpool.Pool, name string) int {
	t.Helper()
	var id int
	err := pool.QueryRow(t.Context(), `INSERT INTO sage.notification_channels
		(type,name,enabled) VALUES ('offline',$1,true) RETURNING id`, name).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	recoveryExec(t, pool, `INSERT INTO sage.notification_rules
		(channel_id,event,min_severity,enabled,delivery_class)
		VALUES ($1,'class:page','critical',true,'page')`, id)
	return id
}

func recoveryExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func recoveryCount(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func recoveryDispatcher(pool *pgxpool.Pool, sink *recoverySink) *notify.Dispatcher {
	store := notify.NewPoolStore(pool, nil)
	d := notify.NewDispatcherWithStore(store, func(string, string, ...any) {})
	d.RegisterSender(sink)
	d.UseOutbox(store)
	return d
}

func recoveryWorker(t *testing.T, f *engineFixture, control *pgxpool.Pool,
	sink *recoverySink, owner string) (*Engine, *notify.Dispatcher) {
	t.Helper()
	e := f.newEngine(owner, f.leader)
	d := recoveryDispatcher(control, sink)
	e.cfg.Notify = d
	e.BindRecovery(t.Context(), 7)
	return e, d
}

// A committed halt, with its post-commit closure deliberately discarded when
// crash is true. No network is involved, but these are real plan transactions.
func recoveryHalt(t *testing.T, f *engineFixture, e *Engine, crash bool) (int64, int64) {
	t.Helper()
	return recoveryHaltFor(t, f, e, crash, chain(1, 101))
}

func recoveryHaltFor(t *testing.T, f *engineFixture, e *Engine, crash bool,
	plan Plan) (int64, int64) {
	t.Helper()
	p := f.approved(plan)
	f.tick()
	f.tick()
	s := f.get(p.ID).Steps[0]
	if s.Runtime.State != StateJudging || s.Runtime.ActionLogID == nil {
		t.Fatalf("wanted an executed action, got %s", s.Runtime.State)
	}
	id := seedRecordedFailure(t, f, s, "pending")
	recoveryExec(t, f.pool, `UPDATE sage.plan_step SET state='failed',verdict='regressed'
		WHERE id=$1`, s.ID)
	var after followUp
	err := e.inTx(t.Context(), func(tx pgx.Tx) error {
		current, ok, err := lockForTick(t.Context(), tx, p.ID)
		if err != nil || !ok {
			return fmt.Errorf("lock=%t err=%v", ok, err)
		}
		after, err = e.halt(t.Context(), tx, current, current.Steps[0],
			"PRIVATE_TEST_DETAIL", nil)
		return err
	})
	if err != nil || after == nil {
		t.Fatalf("halt err=%v missing callback=%t", err, after == nil)
	}
	if !crash {
		if err := after(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return p.ID, id
}

func recoveryTick(t *testing.T, e *Engine) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
}

const countRecoveryEntries = `SELECT count(*) FROM sage.notification_outbox`
const countRecoveryMarkers = `SELECT count(*) FROM sage.notification_state WHERE NOT open`

func TestRecoveryReplayAfterCommitTwoControlWorkers(t *testing.T) {
	f := newEngineFixture(t, "recovery_crash")
	control := planPool(t, "recovery_crash_control")
	recoveryRoute(t, control, "primary")
	sink := &recoverySink{messages: make(chan notify.Event, 8)}
	before, _ := recoveryWorker(t, f, control, sink, "before")
	pid, action := recoveryHalt(t, f, before, true)
	if recoveryCount(t, control, countRecoveryEntries) != 0 {
		t.Fatal("halt sent before commit")
	}
	f.leader.Store(false)
	follower, _ := recoveryWorker(t, f, control, sink, "follower")
	recoveryTick(t, follower)
	if recoveryCount(t, control, countRecoveryEntries) != 0 {
		t.Fatal("follower replayed a recovery")
	}
	f.leader.Store(true)
	left, d := recoveryWorker(t, f, control, sink, "left")
	right, _ := recoveryWorker(t, f, control, sink, "right")
	replayBoth(t, left, right)
	if recoveryCount(t, control, countRecoveryEntries) != 1 ||
		recoveryCount(t, control, countRecoveryMarkers) != 1 {
		t.Fatal("racing startup workers must persist one closed marker and one page")
	}
	r, err := d.DrainOutbox(t.Context())
	if err != nil || r.Sent != 1 || len(sink.messages) != 1 {
		t.Fatalf("drain=%+v err=%v hits=%d", r, err, len(sink.messages))
	}
	msg := <-sink.messages
	if !strings.Contains(msg.Body, fmt.Sprintf("action #%d", action)) ||
		strings.Contains(msg.Body, "PRIVATE_TEST_DETAIL") || !notify.NeverMuted(msg) ||
		!strings.Contains(msg.Body, "db1") || !strings.Contains(msg.Body, "UTC") {
		t.Fatal("replayed page lost its retrospective scope or exposed private details")
	}
	restarted, _ := recoveryWorker(t, f, control, sink, "again")
	recoveryTick(t, restarted)
	if recoveryCount(t, control, countRecoveryEntries) != 1 ||
		countKind(f.events(pid), EventHalted) != 1 || f.get(pid).Status != StatusHalted ||
		f.exec.rollbackCount() != 0 {
		t.Fatal("restart duplicated an entry, audit event or rollback")
	}
}

func replayBoth(t *testing.T, engines ...*Engine) {
	t.Helper()
	var wg sync.WaitGroup
	for _, e := range engines {
		wg.Go(func() {
			if err := e.Tick(t.Context()); err != nil {
				t.Errorf("replay: %v", err)
			}
		})
	}
	wg.Wait()
}

func TestRecoveryReplayAtomicAcrossChannelsAndOneConnection(t *testing.T) {
	f := newEngineFixture(t, "recovery_control_single")
	recoveryRoute(t, f.pool, "primary")
	recoveryRoute(t, f.pool, "secondary")
	recoveryExec(t, f.pool, `ALTER TABLE sage.notification_outbox ADD CONSTRAINT
		simulated_outbox_error CHECK (channel_id % 2 = 1)`)
	cfg := f.pool.Config()
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Close)
	sink := &recoverySink{messages: make(chan notify.Event, 8)}
	before, _ := recoveryWorker(t, f, one, sink, "before")
	recoveryHalt(t, f, before, false)
	if recoveryCount(t, one, countRecoveryEntries) != 1 ||
		recoveryCount(t, one, countRecoveryMarkers) != 1 {
		t.Fatal("a refused insert must roll back its state and leave the successful channel")
	}
	recoveryExec(t, one, `ALTER TABLE sage.notification_outbox
		DROP CONSTRAINT simulated_outbox_error`)
	restarted, d := recoveryWorker(t, f, one, sink, "restart")
	restarted.cfg.Pool = one
	recoveryTick(t, restarted)
	if recoveryCount(t, one, countRecoveryEntries) != 2 ||
		recoveryCount(t, one, countRecoveryMarkers) != 2 {
		t.Fatal("retry should enqueue the missing channel only")
	}
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Sent != 2 ||
		len(sink.messages) != 2 {
		t.Fatalf("drain=%+v err=%v hits=%d", r, err, len(sink.messages))
	}
}

func TestRecoveryReplayTransportReusesTheSameEntry(t *testing.T) {
	f := newEngineFixture(t, "recovery_transport_retry")
	recoveryRoute(t, f.pool, "primary")
	sink := &recoverySink{messages: make(chan notify.Event, 8), err: errors.New("offline")}
	before, d := recoveryWorker(t, f, f.pool, sink, "before")
	recoveryHalt(t, f, before, false)
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Retried != 1 ||
		len(sink.messages) != 1 {
		t.Fatalf("first attempt=%+v err=%v", r, err)
	}
	first := <-sink.messages
	after, d2 := recoveryWorker(t, f, f.pool, sink, "after")
	recoveryTick(t, after)
	sink.err = nil
	recoveryExec(t, f.pool, `UPDATE sage.notification_outbox SET status='sending',
		claimed_until=now()-interval '5 minutes' WHERE status='pending'`)
	if r, err := d2.DrainOutbox(t.Context()); err != nil || r.Sent != 1 ||
		len(sink.messages) != 1 {
		t.Fatalf("lease recovery=%+v err=%v", r, err)
	}
	second := <-sink.messages
	if first.DedupKey == "" || second.DedupKey != first.DedupKey ||
		recoveryCount(t, f.pool, countRecoveryEntries) != 1 ||
		recoveryCount(t, f.pool, `SELECT count(*) FROM sage.notification_outbox
			WHERE attempts=2 AND status='sent'`) != 1 {
		t.Fatal("transport retry must keep the durable entry and stable provider key")
	}
}

// Managed PostgreSQL often denies access to pg_control_system. A database
// scope is still available from the registration and physical database identity.
func TestRecoveryReplayRestrictedIdentityReader(t *testing.T) {
	pool := planPool(t, "recovery_identity")
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// Some builds grant PUBLIC access. Model a restricted managed instance
	// in this disposable database, with both changes rolled back at exit.
	_, err = tx.Exec(t.Context(),
		"REVOKE EXECUTE ON FUNCTION pg_catalog.pg_control_system() FROM PUBLIC, pg_read_all_data")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "SET LOCAL ROLE pg_read_all_data"); err != nil {
		t.Fatal(err)
	}
	var granted bool
	var scope string
	err = tx.QueryRow(t.Context(), `SELECT pg_catalog.has_function_privilege(
		'pg_catalog.pg_control_system()', 'EXECUTE'), `+recoveryScopeSQL, "orders", 1).
		Scan(&granted, &scope)
	if err != nil || granted || len(scope) != 64 {
		t.Fatalf("restricted scope, granted=%t length=%d err=%v", granted, len(scope), err)
	}
	query, err := recoveryScopeExpr(t.Context(), tx)
	if err != nil || query != recoveryScopeSQL {
		t.Fatalf("restricted account did not select the validated fallback, err=%v", err)
	}
}
