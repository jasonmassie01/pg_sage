package analyzer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
)

// Separate source and control stores. Only the last transport is captured.
// Fail one channel lookup without hiding other errors from the real store.
type upgradeChannels struct {
	*notify.PoolStore
	refuse int
}

func (s *upgradeChannels) Channel(ctx context.Context, id int) (*notify.Channel, error) {
	if id == s.refuse {
		return nil, errors.New("channel read interrupted")
	}
	return s.PoolStore.Channel(ctx, id)
}

type upgradeDelivery struct {
	*routeStores
	d     *notify.Dispatcher
	store *upgradeChannels
	old   Finding
}

func newUpgradeDelivery(t *testing.T, two bool) *upgradeDelivery {
	t.Helper()
	r := &routeStores{source: newInventoryHistory(t), control: newInventoryHistory(t).a.pool,
		sink: &routeRecorder{}}
	r.channel(t, "first")
	if two {
		r.channel(t, "second")
	}
	store := &upgradeChannels{PoolStore: notify.NewPoolStore(r.control, nil)}
	d := notify.NewDispatcherWithStore(store, noopLog)
	d.RegisterSender(r.sink)
	d.UseOutbox(store.PoolStore)
	policy, warnings := notify.NewAlertPolicy(0, map[string]int{"warning": 30}, "", "", "")
	if len(warnings) != 0 {
		t.Fatal(warnings)
	}
	d.SetAlertPolicy(policy)
	r.source.a.WithDispatcher(d)
	d.BindSubscriptionFindings(t.Context(), "orders", r.source.a.pool)
	detector := &observedUpgradeDetector{}
	detector.target(18, true)
	return &upgradeDelivery{r, d, store, detector.findings[0]}
}

func (r *upgradeDelivery) drain(t *testing.T, sent int) {
	t.Helper()
	got, err := r.d.DrainOutbox(t.Context())
	if err != nil || got != (notify.DrainResult{Sent: sent}) {
		t.Fatalf("expected %d sends without reminders, got %+v %v", sent, got, err)
	}
}

func (r *upgradeDelivery) routes(t *testing.T, total, open int) {
	t.Helper()
	var n, active int
	const q = `SELECT count(*), count(*) FILTER (WHERE open)
        FROM sage.notification_state WHERE database='orders'`
	err := r.control.QueryRow(t.Context(), q).Scan(&n, &active)
	if err != nil || n != total || active != open {
		t.Fatalf("routes total/open %d/%d, expected %d/%d: %v", n, active, total, open, err)
	}
}

func (r *upgradeDelivery) ageWarnings(t *testing.T) {
	t.Helper()
	mustExec(t, r.control, `UPDATE sage.notification_state
        SET first_sent_at=now()-interval '3 hours', last_sent_at=now()-interval '2 hours'
        WHERE severity='warning'`)
}

func upgradeReview(a *Analyzer) {
	a.eval = newCycleEval()
	a.eval.subscriptions = &subscriptionChanges{
		database: "orders", notify: true, remaining: time.Second,
	}
}

func (r *upgradeDelivery) open(t *testing.T, channels int) {
	t.Helper()
	a := r.source.a
	upgradeReview(a)
	if err := a.finalizeCycle(t.Context(), []Finding{r.old}, nil); err != nil {
		t.Fatal(err)
	}
	r.drain(t, channels)
	r.routes(t, channels, channels)
	if len(r.sink.calls) != channels || r.sink.calls[0].Resolve ||
		r.sink.calls[0].Data["object"] != r.old.ObjectIdentifier {
		t.Fatal("missing original upgrade warning")
	}
}

// Start just after a prior-major retirement. The fixture also runs on
// PG14 where no earlier supported major can be observed.
func (r *upgradeDelivery) owedClosure(t *testing.T) {
	t.Helper()
	r.open(t, 1)
	r.ageWarnings(t)
	h := r.source
	interruptSubscription(t, stageInventory(t, h, 1, signalCritical(t, 73)))
	mustExec(t, h.a.pool, `WITH closed AS (
        UPDATE sage.findings SET status='resolved', resolved_at=now(),
            detail=detail||'{"resolution":"identity_retired"}'::jsonb
        WHERE category='upgrade_readiness' AND status='open'
        RETURNING id,created_at,category,object_identifier,title,severity)
        INSERT INTO sage.subscription_notice
          (database_name,category,object_identifier,finding_id,finding_created_at,
           title,severity,closing,retired)
        SELECT 'orders',category,object_identifier,id,created_at,title,severity,true,true
        FROM closed`)
	checkNoticeCount(t, h, 2)
	upgradeReview(h.a)
}

func (r *upgradeDelivery) checkOwed(t *testing.T, closures int) {
	t.Helper()
	var pending, openings, attempts int
	const q = `SELECT count(*) FILTER (WHERE closing AND retired),
        count(*) FILTER (WHERE NOT closing AND category='subscription_errors'),
        COALESCE(sum(attempt),0) FROM sage.subscription_notice`
	err := r.source.a.pool.QueryRow(t.Context(), q).Scan(&pending, &openings, &attempts)
	if err != nil || pending != closures || openings != 1 || attempts != 0 {
		t.Fatalf("retirements=%d, openings=%d, unexpected leases=%d: %v",
			pending, openings, attempts, err)
	}
}

func TestUpgradeClosureInventoryGap(t *testing.T) {
	for _, mode := range []string{"failed", "superseded"} {
		for _, when := range []string{"activation", "later_review"} {
			t.Run(mode+"/"+when, func(t *testing.T) {
				r := newUpgradeDelivery(t, false)
				r.owedClosure(t)
				ctx, a := t.Context(), r.source.a
				p := a.eval.subscriptions
				if when == "activation" {
					r.d.BindSubscriptionFindings(ctx, "orders", r.control)
					eligible := map[string][]string{"subscription_errors": {"subscription-oid:73"}}
					if err := a.relaySubscriptions(ctx, eligible); err != nil {
						t.Fatal(err)
					}
					r.checkOwed(t, 1)
					r.routes(t, 1, 1)
				}
				if mode == "failed" {
					p.loadErr = errors.New("subscription inventory unavailable")
				} else {
					p.superseded = true
				}
				if when == "activation" {
					r.d.BindSubscriptionFindings(ctx, "orders", a.pool)
					a.ResumeSubscriptionNotices(ctx)
				} else {
					_, err, filter := a.persistFindings(ctx, nil)
					if filter != nil || !errors.Is(err, p.loadErr) {
						t.Fatalf("unexpected review error: %v %v", err, filter)
					}
				}
				r.drain(t, 1)
				r.checkOwed(t, 0)
				r.routes(t, 1, 0)
				assertSignalRetirement(t, r.sink.calls[0], r.sink.calls[1])
			})
		}
	}
}

// A confirmed empty set at cutover, or a check of a different target,
// must leave the refused channel recoverable even after a process restart.
func TestUpgradeClosurePartialRoutes(t *testing.T) {
	for _, mode := range []string{"cutover", "new_target"} {
		t.Run(mode, func(t *testing.T) {
			r := newUpgradeDelivery(t, true)
			r.open(t, 2)
			a, ctx := r.source.a, t.Context()
			const q = `SELECT id FROM sage.notification_channels WHERE name='second'`
			if err := r.control.QueryRow(ctx, q).Scan(&r.store.refuse); err != nil {
				t.Fatal(err)
			}
			upgradeReview(a)
			var observed []string
			if mode == "new_target" {
				observed = []string{"PostgreSQL 14 to 19 via pg_upgrade: U4"}
			}
			a.eval.observeIdentities(upgradeCategory, observed...)
			err := a.finalizeCycle(ctx, nil, map[string]bool{upgradeCategory: true})
			if err == nil || !strings.Contains(err.Error(), "refused on 1") {
				t.Errorf("one unavailable route needs a retry: %v", err)
			}
			r.routes(t, 2, 1)
			r.checkRefusal(t)
			r.drain(t, 1)
			r.ageWarnings(t)
			next, d := r.restart(t)
			r.d = d
			upgradeReview(next.a)
			if err := next.a.finalizeCycle(ctx, nil, nil); err != nil {
				t.Fatal(err)
			}
			checkNoticeCount(t, next, 0)
			r.drain(t, 1)
			r.drain(t, 0)
			r.routes(t, 2, 0)
			for _, e := range r.sink.calls[2:] {
				assertSignalRetirement(t, r.sink.calls[0], e)
				assertUpgradeEpisode(t, a, e)
			}
			r.checkClosedRoutes(t)
		})
	}
}

func (r *upgradeDelivery) checkRefusal(t *testing.T) {
	t.Helper()
	var first int
	const ch = `SELECT id FROM sage.notification_channels WHERE name='first'`
	if err := r.control.QueryRow(t.Context(), ch).Scan(&first); err != nil {
		t.Fatal(err)
	}
	const q = `SELECT count(*) FROM sage.subscription_notice n
        JOIN sage.findings f ON f.id=n.finding_id AND f.created_at=n.finding_created_at
        WHERE n.category='upgrade_readiness' AND n.closing AND n.retired AND n.attempt=1
          AND n.database_name='orders' AND n.accepted_channels=ARRAY[$1::integer]
          AND f.status='resolved' AND f.detail->>'resolution'='identity_retired'`
	var n int
	if err := r.source.a.pool.QueryRow(t.Context(), q, first).Scan(&n); err != nil || n != 1 {
		t.Fatalf("expected one owed closure with the first receipt, found %d: %v", n, err)
	}
}

func assertUpgradeEpisode(t *testing.T, a *Analyzer, e notify.Event) {
	t.Helper()
	var id string
	var at time.Time
	const q = `SELECT id::text, created_at FROM sage.findings
        WHERE category='upgrade_readiness' AND object_identifier=$1 AND status='resolved'`
	err := a.pool.QueryRow(t.Context(), q, e.Data["object"]).Scan(&id, &at)
	if err != nil || e.Data["finding_id"] != id ||
		e.Data["finding_created_at"] != at.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("upgrade closure lost the source episode: %v", err)
	}
}

func (r *upgradeDelivery) checkClosedRoutes(t *testing.T) {
	t.Helper()
	const q = `SELECT count(*), count(DISTINCT channel_id) FROM sage.notification_outbox
        WHERE event='finding_resolved' AND status='sent' AND attempts=1`
	var total, channels int
	err := r.control.QueryRow(t.Context(), q).Scan(&total, &channels)
	if err != nil || total != 2 || channels != 2 {
		t.Fatalf("expected one closure on each route, got %d on %d: %v", total, channels, err)
	}
}

func TestUpgradeClosureWriteFailure(t *testing.T) {
	r := newUpgradeDelivery(t, false)
	r.open(t, 1)
	ctx, a := t.Context(), r.source.a
	mustExec(t, a.pool, `ALTER TABLE sage.subscription_notice
        ADD CONSTRAINT reject_retirement CHECK (NOT retired)`)
	upgradeReview(a)
	a.eval.observeIdentities(upgradeCategory)
	err := a.finalizeCycle(ctx, nil, map[string]bool{upgradeCategory: true})
	if err == nil || !strings.Contains(err.Error(), "reject_retirement") {
		t.Errorf("notice failure missing from review: %v", err)
	}
	if countFindingRows(t, a.pool, upgradeCategory, r.old.ObjectIdentifier, "open") != 1 {
		t.Fatal("source closed without its retirement")
	}
	r.routes(t, 1, 1)
	checkNoticeCount(t, r.source, 0)
	r.drain(t, 0)
	mustExec(t, a.pool, "ALTER TABLE sage.subscription_notice DROP CONSTRAINT reject_retirement")
	if err := a.finalizeCycle(ctx, nil, map[string]bool{upgradeCategory: true}); err != nil {
		t.Fatal(err)
	}
	r.drain(t, 1)
	r.routes(t, 1, 0)
	assertSignalRetirement(t, r.sink.calls[0], r.sink.calls[1])
}

// The analyzer can review before publication and again during teardown.
// Drive those interleavings explicitly, without timing a worker goroutine.
func TestUpgradeClosureDirectHandoff(t *testing.T) {
	for _, mode := range []string{"accepted", "rejected", "draining"} {
		t.Run(mode, func(t *testing.T) {
			ctx, r := t.Context(), newUpgradeDelivery(t, false)
			candidate := newInventoryHistory(t).a
			candidate.WithDispatcher(r.d)
			old := r.source.a
			ordinary := lifecycleFinding("bloat", "public.orders", "warning")
			review := []Finding{ordinary, r.old}
			if mode == "accepted" {
				for range 2 {
					upgradeReview(candidate)
					if err := candidate.finalizeCycle(ctx, review, nil); err != nil {
						t.Fatal(err)
					}
				}
				r.routes(t, 0, 0)
				r.drain(t, 0)
				r.d.BindSubscriptionFindings(ctx, "orders", candidate.pool)
				candidate.ResumeSubscriptionNotices(ctx)
				candidate.ResumeSubscriptionNotices(ctx)
				r.routes(t, 2, 2)
				r.drain(t, 2)
				r.checkAccepted(t, candidate)
				return
			}
			r.open(t, 1)
			if mode == "draining" {
				r.d.BindSubscriptionFindings(ctx, "orders", candidate.pool)
				candidate = old
			} else if err := UpsertFindings(ctx, candidate.pool, []Finding{r.old}); err != nil {
				t.Fatal(err)
			}
			upgradeReview(candidate)
			candidate.eval.observeIdentities(upgradeCategory)
			cats := map[string]bool{upgradeCategory: true}
			if err := candidate.finalizeCycle(ctx, []Finding{ordinary}, cats); err != nil {
				t.Fatal(err)
			}
			candidate.ResumeSubscriptionNotices(ctx)
			r.routes(t, 1, 1)
			r.drain(t, 0)
		})
	}
}

func (r *upgradeDelivery) checkAccepted(t *testing.T, a *Analyzer) {
	t.Helper()
	seen := map[any]bool{}
	for _, e := range r.sink.calls {
		if e.Resolve || e.Type != "finding_opened" || e.Data["database"] != "orders" {
			t.Fatal("unexpected direct event after acceptance")
		}
		seen[e.Data["category"]] = true
		if e.Data["category"] == upgradeCategory {
			assertNoticeSource(t, &signalHistory{a: a}, e)
		}
	}
	if !seen["bloat"] || !seen[upgradeCategory] || len(r.sink.calls) != 2 {
		t.Fatal("expected one ordinary and one upgrade opening")
	}
}

// An accepted runtime may still be waiting for its first snapshot.
// Neither an empty first review nor an unavailable collector proves an opening.
func TestUpgradeClosureBeforeSnapshot(t *testing.T) {
	for _, mode := range []string{"activation", "no_snapshot"} {
		t.Run(mode, func(t *testing.T) {
			r := newUpgradeDelivery(t, false)
			r.owedClosure(t)
			a, ctx := r.source.a, t.Context()
			a.eval = nil
			if mode == "activation" {
				a.ResumeSubscriptionNotices(ctx)
			} else if err := a.holdSubscriptionCycle(ctx, errNoSnapshot); !errors.Is(err, errNoSnapshot) {
				t.Fatalf("snapshot error lost: %v", err)
			}
			r.drain(t, 1)
			r.checkOwed(t, 0)
			r.routes(t, 1, 0)
			assertSignalRetirement(t, r.sink.calls[0], r.sink.calls[1])
		})
	}
}

// A late retirement has the same display key as the new owner's check.
// It must not close that generation, even when both databases used id 1.
func TestUpgradeClosureNewerEpisode(t *testing.T) {
	r := newUpgradeDelivery(t, false)
	r.open(t, 1)
	ctx, a := t.Context(), newInventoryHistory(t).a
	a.WithDispatcher(r.d)
	r.d.BindSubscriptionFindings(ctx, "orders", a.pool)
	upgradeReview(a)
	if err := a.finalizeCycle(ctx, []Finding{r.old}, nil); err != nil {
		t.Fatal(err)
	}
	r.drain(t, 1)
	previous, next := r.sink.calls[0], r.sink.calls[1]
	assertNoticeSource(t, &signalHistory{a: a}, next)
	if previous.Data["finding_created_at"] == next.Data["finding_created_at"] {
		t.Fatal("expected distinct finding episodes")
	}
	close := notify.FindingResolvedEvent(r.old.Title, "orders", upgradeCategory,
		r.old.ObjectIdentifier, r.old.Severity)
	close.Data["resolution"] = notify.IdentityRetired
	for _, field := range []string{"finding_id", "finding_created_at"} {
		close.Data[field] = previous.Data[field]
	}
	got, err := r.d.Submit(ctx, close)
	if err != nil || got != (notify.DispatchResult{Suppressed: 1}) {
		t.Fatalf("earlier generation displaced the current warning: %+v %v", got, err)
	}
	r.routes(t, 1, 1)
	r.drain(t, 0)
	upgradeReview(a)
	a.eval.observeIdentities(upgradeCategory, r.old.ObjectIdentifier)
	if err := a.finalizeCycle(ctx, nil, map[string]bool{upgradeCategory: true}); err != nil {
		t.Fatal(err)
	}
	r.drain(t, 1)
	r.routes(t, 1, 0)
	recovery := r.sink.calls[2]
	if !recovery.Resolve || recovery.Data["resolution"] != nil ||
		!strings.HasPrefix(recovery.Subject, "Resolved") {
		t.Fatal("confirmed recovery was incorrectly retired")
	}
	assertUpgradeEpisode(t, a, recovery)
}

// Restore a failed channel and run the outbox before the next analyzer
// review. The source already retired its warning, but the control route
// remains open. The channel is still owed its neutral retirement.
func TestUpgradeClosureBeforeRetry(t *testing.T) {
	for _, mode := range []string{"reminder", "queued_opening"} {
		t.Run(mode, func(t *testing.T) {
			r := newUpgradeDelivery(t, false)
			ctx, a := t.Context(), r.source.a
			upgradeReview(a)
			if err := a.finalizeCycle(ctx, []Finding{r.old}, nil); err != nil {
				t.Fatal(err)
			}
			want := notify.DrainResult{Cancelled: 1}
			if mode == "reminder" {
				r.drain(t, 1)
				r.ageWarnings(t)
				got, err := r.d.DrainOutbox(ctx)
				if err != nil || got != (notify.DrainResult{Sent: 1, Reminders: 1}) {
					t.Fatalf("current warning did not repeat: %+v %v", got, err)
				}
				r.ageWarnings(t)
				want.Reminders = 1
			}
			before := len(r.sink.calls)
			const q = `SELECT id FROM sage.notification_channels WHERE name='first'`
			if err := r.control.QueryRow(ctx, q).Scan(&r.store.refuse); err != nil {
				t.Fatal(err)
			}
			upgradeReview(a)
			a.eval.observeIdentities(upgradeCategory)
			err := a.finalizeCycle(ctx, nil, map[string]bool{upgradeCategory: true})
			if err == nil || !strings.Contains(err.Error(), "refused on 1") {
				t.Fatalf("expected a failed route: %v", err)
			}
			checkNoticeCount(t, r.source, 1)
			r.routes(t, 1, 1)
			r.store.refuse = 0
			got, err := r.d.DrainOutbox(ctx)
			if err != nil || got != want || len(r.sink.calls) != before {
				t.Fatalf("obsolete warning escaped before retry: %+v %v", got, err)
			}
			r.finishRetry(t, before)
		})
	}
}

func (r *upgradeDelivery) finishRetry(t *testing.T, before int) {
	t.Helper()
	a := r.source.a
	upgradeReview(a)
	if err := a.finalizeCycle(t.Context(), nil, nil); err != nil {
		t.Fatal(err)
	}
	checkNoticeCount(t, r.source, 0)
	r.routes(t, 1, 0)
	r.drain(t, 1)
	r.drain(t, 0)
	e := r.sink.calls[before]
	if !e.Resolve || e.Data["resolution"] != notify.IdentityRetired ||
		e.Data["object"] != r.old.ObjectIdentifier {
		t.Fatal("successful retry lost the neutral retirement")
	}
}
