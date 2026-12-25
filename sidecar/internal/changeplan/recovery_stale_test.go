package changeplan

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
)

func TestRecoveryReplayManualRollbackPreventsStalePage(t *testing.T) {
	f := newEngineFixture(t, "recovery_operator")
	recoveryRoute(t, f.pool, "primary")
	sink := &recoverySink{messages: make(chan notify.Event, 8)}
	before, d := recoveryWorker(t, f, f.pool, sink, "before")
	_, a := recoveryHalt(t, f, before, false)
	recoveryExec(t, f.pool, `UPDATE sage.action_log SET outcome='rolling_back' WHERE id=$1`, a)
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Sent != 0 ||
		len(sink.messages) != 0 || recoveryCount(t, f.pool, `SELECT count(*)
		FROM sage.notification_outbox WHERE status='pending' AND attempts=0`) != 1 {
		t.Fatalf("operator is still rolling back, drain=%+v err=%v", r, err)
	}
	recoveryExec(t, f.pool, `UPDATE sage.action_log SET outcome='rolled_back' WHERE id=$1`, a)
	recoveryExec(t, f.pool, `UPDATE sage.notification_outbox SET next_attempt_at=now()`)
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Sent != 0 ||
		len(sink.messages) != 0 || recoveryCount(t, f.pool, `SELECT count(*)
		FROM sage.notification_outbox WHERE status='cancelled' AND attempts=0`) != 1 {
		t.Fatalf("operator already recovered this action, drain=%+v err=%v", r, err)
	}
	items, err := f.store.ListNeedingPerson(t.Context())
	if err != nil || len(items) != 1 || items[0].Recovery == nil ||
		items[0].Recovery.State != StateReverted {
		t.Fatalf("the Inbox must ask for workload inspection after a manual reversal, err=%v", err)
	}
	_, b := recoveryHalt(t, f, before, true)
	recoveryExec(t, f.pool, `UPDATE sage.action_log SET outcome='rolled_back' WHERE id=$1`, b)
	after, _ := recoveryWorker(t, f, f.pool, sink, "fresh")
	recoveryTick(t, after)
	if recoveryCount(t, f.pool, countRecoveryEntries) != 1 {
		t.Fatal("operator completed recovery before startup but a new page was queued")
	}
}

func TestRecoveryReplayDatabaseReplacementAndLifetime(t *testing.T) {
	f := newEngineFixture(t, "recovery_former")
	next := newEngineFixture(t, "recovery_current")
	control := planPool(t, "recovery_replacement_control")
	recoveryRoute(t, control, "primary")
	sink := &recoverySink{messages: make(chan notify.Event, 8)}
	d := recoveryDispatcher(control, sink)
	old := f.newEngine("former", f.leader)
	old.cfg.Notify = d
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	old.BindRecovery(ctx, 7)
	id, _ := recoveryHalt(t, f, old, false)
	fresh := next.newEngine("current", next.leader)
	fresh.cfg.Notify = d
	fresh.BindRecovery(t.Context(), 7)
	other, _ := recoveryHalt(t, next, fresh, true)
	if id != other {
		t.Fatal("fixture must reuse the same plan number for the same logical database")
	}
	stop() // Late cleanup of the old runtime must not remove its replacement.
	recoveryTick(t, old)
	recoveryTick(t, fresh)
	r, err := d.DrainOutbox(t.Context())
	if err != nil || r.Sent != 1 || len(sink.messages) != 1 ||
		recoveryCount(t, control, countRecoveryEntries) != 2 ||
		recoveryCount(t, control, `SELECT count(*) FROM sage.notification_outbox
			WHERE status='cancelled'`) != 1 {
		t.Fatalf("expected one new page and one cancelled stale page, drain=%+v err=%v", r, err)
	}
	if recoveryCount(t, control, `SELECT count(*) FROM sage.notification_outbox
		WHERE status='sent' AND dedup_key=$1`, (<-sink.messages).DedupKey) != 1 {
		t.Fatal("the sent notification did not belong to the replacement")
	}
}

func TestRecoveryReplayScopeAndLeaderExpiry(t *testing.T) {
	f := newEngineFixture(t, "recovery_scope")
	recoveryRoute(t, f.pool, "primary")
	sink := &recoverySink{messages: make(chan notify.Event, 8)}
	before, d := recoveryWorker(t, f, f.pool, sink, "before")
	recoveryHalt(t, f, before, false)
	f.leader.Store(false)
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Sent != 0 ||
		len(sink.messages) != 0 || recoveryCount(t, f.pool, `SELECT count(*)
		FROM sage.notification_outbox WHERE status='pending' AND attempts=0`) != 1 {
		t.Fatalf("follower must defer a claimed Page, drain=%+v err=%v", r, err)
	}
	f.leader.Store(true)
	current := f.newEngine("changed", f.leader)
	current.cfg.Notify = d
	current.BindRecovery(t.Context(), 71) // Same name and database, different registration.
	recoveryTick(t, current)
	recoveryExec(t, f.pool, `UPDATE sage.notification_outbox SET next_attempt_at=now()`)
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Sent != 0 ||
		len(sink.messages) != 0 || recoveryCount(t, f.pool, `SELECT count(*)
		FROM sage.notification_outbox WHERE status='cancelled'`) != 1 {
		t.Fatalf("a new registration cannot receive the former scope's page: %+v %v", r, err)
	}
}

func TestRecoveryReplayOldUnmarkedAndSupersededHalts(t *testing.T) {
	f := newEngineFixture(t, "recovery_older")
	recoveryRoute(t, f.pool, "primary")
	sink := &recoverySink{messages: make(chan notify.Event, 8)}
	e, _ := recoveryWorker(t, f, f.pool, sink, "before")
	// No stamp on a pre-upgrade or unbound dispatcher's original halt.
	recoveryHalt(t, f, f.engine, true)
	p1, _ := recoveryHalt(t, f, e, true)
	recoveryExec(t, f.pool, `UPDATE sage.plan SET status='cancelled' WHERE id=$1`, p1)
	p2, _ := recoveryHalt(t, f, e, true)
	recoveryExec(t, f.pool, `UPDATE sage.plan_step SET resumed_at=now() WHERE plan_id=$1`, p2)
	p3, _ := recoveryHalt(t, f, e, true)
	recoveryExec(t, f.pool, `INSERT INTO sage.plan_event
		(plan_id, kind, plan_hash, actor, detail, created_at)
		SELECT plan_id, kind, plan_hash, actor, detail, now()-interval '24 hours'
		FROM sage.plan_event WHERE plan_id=$1 AND kind='halted'`, p3)
	p4, _ := recoveryHalt(t, f, e, true)
	recoveryExec(t, f.pool, `INSERT INTO sage.plan_event
		(plan_id, kind, plan_hash, actor, detail)
		SELECT plan_id, kind, plan_hash, actor, detail || '{"recovery_ticket":"bad"}'::jsonb
		FROM sage.plan_event WHERE plan_id=$1 AND kind='halted'`, p4)
	after, _ := recoveryWorker(t, f, f.pool, sink, "after")
	recoveryTick(t, after)
	if recoveryCount(t, f.pool, countRecoveryEntries) != 0 {
		t.Error("old, cancelled, malformed and resumed halts are never paged")
	}
	items, err := f.store.ListNeedingPerson(t.Context())
	if err != nil || len(items) != 4 {
		t.Fatalf("bounded delivery must not expire the unresolved Inbox items: %d %v",
			len(items), err)
	}
}

func TestRecoveryReplayBoundedProgress(t *testing.T) {
	f := newEngineFixture(t, "recovery_many")
	recoveryRoute(t, f.pool, "primary")
	sink := &recoverySink{messages: make(chan notify.Event, 32)}
	e, _ := recoveryWorker(t, f, f.pool, sink, "before")
	const total = 12
	// Failed indexes continue to count against the ten-per-table limit.
	// Use two tables so the fixture can reach twelve outstanding incidents.
	for i := range total {
		p := chain(1, 101)
		if i%2 == 1 {
			p = chain(1, 102)
			p.Steps[0].ProposedSQL = strings.Replace(p.Steps[0].ProposedSQL,
				"public.orders", "public.receipts", 1)
		}
		recoveryHaltFor(t, f, e, true, p)
	}
	after, _ := recoveryWorker(t, f, f.pool, sink, "after")
	recoveryTick(t, after)
	first := recoveryCount(t, f.pool, countRecoveryEntries)
	if first < 1 || first > 10 {
		t.Fatalf("expected 1-10 items in the first bounded batch, got %d", first)
	}
	for i := range 4 {
		f.clock.Add(2 * time.Minute)
		recoveryTick(t, after)
		if n := recoveryCount(t, f.pool, countRecoveryEntries); n == total {
			return
		} else if n < first || n > total {
			t.Fatalf("bad count %d on tick %d", n, i)
		}
	}
	t.Fatal("later incidents starved behind the first page")
}

// The old owner loses the lease after taking the plan lock. It can finish its
// transaction but must leave delivery to the new leader on the same database.
func TestRecoveryReplayLeadershipChangedDuringHalt(t *testing.T) {
	f := newEngineFixture(t, "recovery_lease")
	recoveryRoute(t, f.pool, "primary")
	sink := &recoverySink{messages: make(chan notify.Event, 8)}
	before := f.newEngine("former", &atomic.Bool{})
	before.cfg.Notify = recoveryDispatcher(f.pool, sink)
	before.BindRecovery(t.Context(), 7)
	pid, _ := recoveryHalt(t, f, before, false)
	if recoveryCount(t, f.pool, countRecoveryEntries) != 0 {
		t.Fatal("old leader must not dispatch a recovery")
	}
	after, d := recoveryWorker(t, f, f.pool, sink, "new")
	recoveryTick(t, after)
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Sent != 1 ||
		len(sink.messages) != 1 || countKind(f.events(pid), EventHalted) != 1 {
		t.Fatalf("new leader lost a committed failure: drain=%+v err=%v", r, err)
	}
}

// A detached or reassigned action must not turn an operator's completed
// reversal back into a live failure, either at replay or on an existing lease.
func TestRecoveryReplayReceiptDetached(t *testing.T) {
	f := newEngineFixture(t, "recovery_detached")
	recoveryRoute(t, f.pool, "primary")
	sink := &recoverySink{messages: make(chan notify.Event, 8)}
	before, d := recoveryWorker(t, f, f.pool, sink, "before")
	pid, first := recoveryHalt(t, f, before, false)
	pid2, second := recoveryHalt(t, f, before, true)
	recoveryExec(t, f.pool, `UPDATE sage.action_log SET outcome='rolled_back'
		WHERE id IN ($1,$2)`, first, second)
	recoveryExec(t, f.pool, `UPDATE sage.plan_step SET action_log_id=NULL
		WHERE plan_id IN ($1,$2)`, pid, pid2)
	recoveryTick(t, before)
	r, err := d.DrainOutbox(t.Context())
	if err != nil || r.Sent != 0 || len(sink.messages) != 0 ||
		recoveryCount(t, f.pool, countRecoveryEntries) != 1 ||
		recoveryCount(t, f.pool, `SELECT count(*) FROM sage.notification_outbox
			WHERE status='cancelled' AND attempts=0`) != 1 {
		t.Fatalf("detached receipt was still eligible, drain=%+v err=%v", r, err)
	}
}
