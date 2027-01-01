package analyzer

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
)

// Use the real analyzer, channel policy, source and control stores. Set the
// quiet interval around the current time. Move only clocks in this private
// fixture, so no send has to wait for the next local morning.
func (r *upgradeDelivery) quiet(t *testing.T) {
	t.Helper()
	now := time.Now().UTC()
	start := now.Add(-time.Hour).Format("15:04")
	end := now.Add(time.Hour).Format("15:04")
	p, warns := notify.NewAlertPolicy(0, map[string]int{"warning": 30}, start, end, "UTC")
	if len(warns) != 0 {
		t.Fatal(warns)
	}
	r.d.SetAlertPolicy(p)
}

func (r *upgradeDelivery) morning(t *testing.T, want int) {
	t.Helper()
	p, warns := notify.NewAlertPolicy(0, map[string]int{"warning": 30}, "", "", "UTC")
	if len(warns) != 0 {
		t.Fatal(warns)
	}
	r.d.SetAlertPolicy(p)
	mustExec(t, r.control, `UPDATE sage.notification_outbox SET next_attempt_at=now()
        WHERE database='orders' AND status='pending'`)
	r.drain(t, want)
	r.drain(t, 0)
}

func (r *upgradeDelivery) refuseChannel(t *testing.T, name string) {
	t.Helper()
	const q = `SELECT id FROM sage.notification_channels WHERE name=$1`
	if err := r.control.QueryRow(t.Context(), q, name).Scan(&r.store.refuse); err != nil {
		t.Fatal(err)
	}
}

func (r *upgradeDelivery) retire(t *testing.T, h *signalHistory) {
	t.Helper()
	a := h.a
	upgradeReview(a)
	a.eval.observeIdentities(upgradeCategory)
	err := a.finalizeCycle(t.Context(), nil, map[string]bool{upgradeCategory: true})
	want := 0
	if r.store.refuse != 0 {
		want = 1
		if err == nil || !strings.Contains(err.Error(), "refused on 1") {
			t.Fatalf("expected one refused retirement: %v", err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	checkNoticeCount(t, h, want)
	if countFindingRows(t, a.pool, upgradeCategory, r.old.ObjectIdentifier, "resolved") != 1 {
		t.Fatal("the source did not finish retiring its old check")
	}
}

func (r *upgradeDelivery) waiting(t *testing.T, warnings, reminders, closures int) {
	t.Helper()
	const q = `SELECT count(*) FILTER (WHERE event='finding_opened'),
        count(*) FILTER (WHERE payload#>>'{data,reminder}'='true'),
        count(*) FILTER (WHERE event='finding_resolved')
        FROM sage.notification_outbox WHERE database='orders' AND status='pending'
          AND next_attempt_at>now()`
	var w, m, c int
	err := r.control.QueryRow(t.Context(), q).Scan(&w, &m, &c)
	if err != nil || w != warnings || m != reminders || c != closures {
		t.Fatalf("waiting warnings/reminders/closures=%d/%d/%d, want %d/%d/%d: %v",
			w, m, c, warnings, reminders, closures, err)
	}
}

// CHECK-01. A future reminder does not mean the channel missed the warning.
func TestUpgradeClosureQuietReminder(t *testing.T) {
	r := newUpgradeDelivery(t, true)
	r.open(t, 2)
	r.ageWarnings(t)
	r.quiet(t)
	r.refuseChannel(t, "second")
	r.retire(t, r.source)
	r.checkRefusal(t)
	r.routes(t, 2, 1)
	// A failed lookup leaves the reminder due. Once readable, the channel
	// schedules it before the analyzer retries its refused retirement.
	r.drain(t, 0)
	r.waiting(t, 0, 0, 1)
	r.store.refuse = 0
	got, err := r.d.DrainOutbox(t.Context())
	if err != nil || got != (notify.DrainResult{Reminders: 1}) {
		t.Fatalf("expected one deferred reminder: %+v %v", got, err)
	}
	r.waiting(t, 1, 1, 1)
	r.source.a.ResumeSubscriptionNotices(t.Context())
	checkNoticeCount(t, r.source, 0)
	r.routes(t, 2, 0)
	r.waiting(t, 0, 0, 2)
	r.morning(t, 2)
	r.checkClosedRoutes(t)
	for _, e := range r.sink.calls[2:] {
		assertSignalRetirement(t, r.sink.calls[0], e)
		assertUpgradeEpisode(t, r.source.a, e)
	}
}

// CHECK-02. Both transitions use the same alias, category and check. Only
// the original warning reached the channel before the quiet interval.
func TestUpgradeClosureQuietReplacement(t *testing.T) {
	r := newUpgradeDelivery(t, false)
	r.open(t, 1)
	r.quiet(t)
	r.retire(t, r.source)
	r.routes(t, 1, 0)
	r.waiting(t, 0, 0, 1)
	next := newInventoryHistory(t)
	a := next.a
	a.WithDispatcher(r.d)
	r.d.BindSubscriptionFindings(t.Context(), "orders", a.pool)
	upgradeReview(a)
	if err := a.finalizeCycle(t.Context(), []Finding{r.old}, nil); err != nil {
		t.Fatal(err)
	}
	r.routes(t, 1, 1)
	r.waiting(t, 1, 0, 1)
	r.retire(t, next)
	r.routes(t, 1, 0)
	r.waiting(t, 0, 0, 1)
	r.morning(t, 1)
	if len(r.sink.calls) != 2 {
		t.Fatalf("expected only the original warning and retirement, got %d", len(r.sink.calls))
	}
	assertSignalRetirement(t, r.sink.calls[0], r.sink.calls[1])
	assertUpgradeEpisode(t, r.source.a, r.sink.calls[1])
}

// Pause precisely after the worker claims a warning and loads the channel,
// before it can enter Schedule. The first reminder schedule precedes ClaimDue.
type upgradeRoutePause struct {
	*notify.PoolStore
	claimed atomic.Bool
	ready   chan struct{}
	release chan struct{}
}

func (s *upgradeRoutePause) ClaimDue(ctx context.Context, now time.Time,
	limit int) ([]notify.OutboxEntry, error) {
	rows, err := s.PoolStore.ClaimDue(ctx, now, limit)
	if err == nil && len(rows) == 1 && rows[0].Event == "finding_opened" {
		s.claimed.Store(true)
	}
	return rows, err
}

func (s *upgradeRoutePause) Schedule(ctx context.Context, key notify.StateKey,
	fn func(*notify.NotifyState) notify.ScheduleStep) (bool, error) {
	if s.claimed.Swap(false) {
		close(s.ready)
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-s.release:
		}
	}
	return s.PoolStore.Schedule(ctx, key, fn)
}

type upgradeDrain struct {
	result notify.DrainResult
	err    error
}

// CHECK-03. Both the source retirement and the failed control lookup
// complete before the delayed worker can examine its still-open route.
func TestUpgradeClosureDelayedRoute(t *testing.T) {
	for _, mode := range []string{"queued_opening", "reminder"} {
		t.Run(mode, func(t *testing.T) {
			r := newUpgradeDelivery(t, false)
			a := r.source.a
			upgradeReview(a)
			if err := a.finalizeCycle(t.Context(), []Finding{r.old}, nil); err != nil {
				t.Fatal(err)
			}
			want := notify.DrainResult{Cancelled: 1}
			if mode == "reminder" {
				r.drain(t, 1)
				r.ageWarnings(t)
				want.Reminders = 1
			}
			before := len(r.sink.calls)
			r.retireBeforeRouteCheck(t, want)
			if len(r.sink.calls) != before {
				t.Fatal("worker sent a warning after retirement")
			}
			r.finishRetry(t, before)
		})
	}
}

func (r *upgradeDelivery) retireBeforeRouteCheck(t *testing.T, want notify.DrainResult) {
	t.Helper()
	s := &upgradeRoutePause{PoolStore: r.store.PoolStore,
		ready: make(chan struct{}), release: make(chan struct{})}
	r.d.UseOutbox(s)
	done := make(chan upgradeDrain, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go func() {
		got, err := r.d.DrainOutbox(ctx)
		done <- upgradeDrain{got, err}
	}()
	select {
	case early := <-done:
		t.Fatalf("drain did not reach the route check: %+v %v", early.result, early.err)
	case <-ctx.Done():
		t.Fatal("worker did not reach the route check")
	case <-s.ready:
	}
	r.refuseChannel(t, "first")
	r.retire(t, r.source)
	r.routes(t, 1, 1)
	r.store.refuse = 0
	close(s.release)
	select {
	case result := <-done:
		if result.err != nil || result.result != want {
			t.Fatalf("stale source decision reached delivery: %+v %v", result.result, result.err)
		}
	case <-ctx.Done():
		t.Fatal("worker did not release its claim")
	}
}
