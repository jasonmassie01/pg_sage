package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Use isolated action rows and metric series. The adjacent reviewed rollback
// suite races operators on one claim and exercises nil gates and stale proofs.
func requireOneRollbackMetric(t *testing.T, db, outcome string) {
	t.Helper()
	got := seriesOf(db)
	if len(got) != 1 || got[0].Class != "index" || got[0].Outcome != outcome || got[0].Count != 1 {
		t.Fatalf("outcomes %v, want a single index/%s", got, outcome)
	}
}

func TestReviewedRollbackMetricsAtCommit(t *testing.T) {
	f, r := reviewedIndex(t)
	db := testDatabase(t)
	f.e.WithDatabaseName(db)
	claims := 0
	gate := func(_ context.Context, claim func() error) error {
		if err := claim(); err != nil {
			return err
		}
		claims++
		assertReviewedClaim(t, f, r.ID, "rolling_back", true)
		if got := seriesOf(db); len(got) != 0 {
			t.Fatalf("counted a claim as terminal: %v", got)
		}
		return nil
	}
	if err := f.e.RollbackReviewed(f.ctx, r, "writes slowed", gate); err != nil {
		t.Fatal(err)
	}
	assertReviewedClaim(t, f, r.ID, "rolled_back", false)
	requireOneRollbackMetric(t, db, "rolled_back")
	if err := f.e.RollbackReviewed(f.ctx, r, "replay", gate); err == nil || claims != 1 {
		t.Fatalf("replayed a completed review: err=%v claims=%d", err, claims)
	}
	assertReviewedClaim(t, f, r.ID, "rolled_back", false)
	requireOneRollbackMetric(t, db, "rolled_back")
}

func TestReviewedRollbackMetricsAbortedClaim(t *testing.T) {
	f, r := reviewedIndex(t)
	db := testDatabase(t)
	f.e.WithDatabaseName(db)
	deny := func(context.Context, func() error) error { return context.Canceled }
	denied := f.e.RollbackReviewed(f.ctx, r, "writes slowed", deny)
	if !errors.Is(denied, context.Canceled) {
		t.Fatalf("reservation denial: %v", denied)
	}
	assertReviewedClaim(t, f, r.ID, "success", true)
	if got := seriesOf(db); len(got) != 0 {
		t.Fatalf("counted a refused claim: %v", got)
	}
	mustExec(t, f.pool, f.ctx, `CREATE FUNCTION public.stop_claim() RETURNS trigger
 LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'abort reviewed claim'; END $$`)
	mustExec(t, f.pool, f.ctx, `CREATE TRIGGER stop_claim AFTER UPDATE OF outcome
 ON sage.action_log FOR EACH ROW WHEN (NEW.outcome='rolling_back')
 EXECUTE FUNCTION public.stop_claim()`)
	gate := func(_ context.Context, claim func() error) error { return claim() }
	err := f.e.RollbackReviewed(f.ctx, r, "writes slowed", gate)
	if err == nil || !strings.Contains(err.Error(), "abort reviewed claim") {
		t.Fatalf("abort: %v", err)
	}
	assertReviewedClaim(t, f, r.ID, "success", true)
	if got := seriesOf(db); len(got) != 0 {
		t.Fatalf("counted a rolled back transaction: %v", got)
	}
}

func TestReviewedRollbackMetricsFailedInverse(t *testing.T) {
	f, r := reviewedIndex(t)
	db := testDatabase(t)
	f.e.WithDatabaseName(db)
	defer holdLock(t, f.ctx, f.pool, "public.oncall_undo", "SHARE UPDATE EXCLUSIVE")()
	gate := func(_ context.Context, claim func() error) error { return claim() }
	err := f.e.RollbackReviewed(f.ctx, r, "writes slowed", gate)
	if err == nil || !strings.Contains(err.Error(), "55P03") {
		t.Fatalf("lock timeout: %v", err)
	}
	assertReviewedClaim(t, f, r.ID, "rollback_failed", true)
	requireOneRollbackMetric(t, db, "failed")
}

// Recovery settlement and its caller may both deliver the failed terminal
// outcome. A richer reason is allowed, but delivering it is not another failure.
func TestReviewedRollbackMetricsConcurrentRedelivery(t *testing.T) {
	db := testDatabase(t)
	pool, _, ctx := ownMetricsPool(t, db)
	id := insertDecidedIndexAction(t, ctx, pool, "rolling_back", "")
	const senders = 6
	ready := make(chan struct{})
	results := make(chan error, senders)
	for range senders {
		go func() {
			<-ready
			results <- recordActionOutcome(ctx, pool, nopLog, id, "rollback_failed", "lock timeout")
		}()
	}
	close(ready)
	for range senders {
		if err := <-results; err != nil {
			t.Errorf("delivery: %v", err)
		}
	}
	requireOneRollbackMetric(t, db, "failed")
	var measured time.Time
	err := pool.QueryRow(ctx, `SELECT measured_at FROM sage.action_log WHERE id=$1`, id).
		Scan(&measured)
	if err != nil || measured.IsZero() {
		t.Fatalf("first receipt timestamp=%v err=%v", measured, err)
	}
	const detail = "lock timeout while reverting index"
	if err := recordActionOutcome(ctx, pool, nopLog, id, "rollback_failed", detail); err != nil {
		t.Fatal(err)
	}
	var outcome, reason string
	err = pool.QueryRow(ctx, `SELECT outcome,rollback_reason FROM sage.action_log
  WHERE id=$1 AND measured_at=$2`, id, measured).Scan(&outcome, &reason)
	if err != nil || outcome != "rollback_failed" || reason != detail {
		t.Fatalf("outcome=%q reason=%q err=%v", outcome, reason, err)
	}
	requireOneRollbackMetric(t, db, "failed")
}

func TestReviewedRollbackMetricsConcurrentClaims(t *testing.T) {
	f, r := reviewedIndex(t)
	db := testDatabase(t)
	f.e.WithDatabaseName(db)
	gate := func(_ context.Context, claim func() error) error { return claim() }
	cancelled, stop := context.WithCancel(f.ctx)
	stop()
	err := f.e.RollbackReviewed(cancelled, r, "cancelled review", gate)
	if !errors.Is(err, context.Canceled) || len(seriesOf(db)) != 0 {
		t.Fatalf("cancelled claim: err=%v outcomes=%v", err, seriesOf(db))
	}
	assertReviewedClaim(t, f, r.ID, "success", true)
	ready := make(chan struct{})
	results := make(chan error, 2)
	for range cap(results) {
		go func() {
			<-ready
			results <- f.e.RollbackReviewed(f.ctx, r, "writes slowed", gate)
		}()
	}
	close(ready)
	wins := 0
	for range cap(results) {
		if err := <-results; err == nil {
			wins++
		}
	}
	assertReviewedClaim(t, f, r.ID, "rolled_back", false)
	var attempts, recorded int
	err = f.pool.QueryRow(f.ctx, `SELECT count(*),count(*) FILTER(WHERE
   effect_kind='recovery' AND action_id=$1 AND state='recorded' AND settled_at IS NOT NULL)
   FROM sage.execution_attempt WHERE source_action_id=$1`, r.ID).Scan(&attempts, &recorded)
	if err != nil || wins != 1 || attempts != 1 || recorded != 1 {
		t.Fatalf("wins=%d attempts=%d recorded=%d err=%v", wins, attempts, recorded, err)
	}
	requireOneRollbackMetric(t, db, "rolled_back")
}
