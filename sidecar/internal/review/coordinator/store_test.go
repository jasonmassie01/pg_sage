package coordinator

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m.Run, "internal/review/coordinator")) }

func fixture(t *testing.T) (*Coordinator, int64) {
	t.Helper()
	// Unscoped history is local to the physical database. Reusing the package
	// pool lets one test's hourly rows satisfy another test's cold start.
	p := testdb.PoolFor(t, testdb.CreateDatabase(t, "review_case"))
	ctx := context.Background()
	if err := schema.Bootstrap(ctx, p); err != nil {
		t.Fatal(err)
	}
	var id int64
	err := p.QueryRow(ctx, `INSERT INTO sage.review_run
  (database_name,kind,rubric_version,status,finished_at)
  VALUES ($1,'review','v1','done',now()) RETURNING id`, t.Name()).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Review.DeepReview.Enabled = true
	return &Coordinator{Pool: p, Database: t.Name(), Owner: "leader", Config: cfg}, id
}

func TestSingleOwnerAndFencing(t *testing.T) {
	c, id := fixture(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	claims := make(chan *episode, 4)
	for range 4 {
		wg.Go(func() {
			ep, err := c.claim(ctx, id)
			if err != nil {
				t.Error(err)
			}
			if ep != nil {
				claims <- ep
			}
		})
	}
	wg.Wait()
	if len(claims) != 1 {
		t.Fatalf("%d owners", len(claims))
	}
	assertReclaimed(t, c, id, <-claims)
}

func assertReclaimed(t *testing.T, c *Coordinator, id int64, old *episode) {
	t.Helper()
	ctx := context.Background()
	if _, err := c.Pool.Exec(ctx, `UPDATE sage.review_investigation SET lease_until=now()
   WHERE run_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	next, err := c.claim(ctx, 0)
	if err != nil || next == nil || next.Revision <= old.Revision {
		t.Fatalf("reclaim %+v %v", next, err)
	}
	if err := old.reserve(ctx, 1, 0); !errors.Is(err, ErrFence) {
		t.Fatalf("stale spent: %v", err)
	}
	if err := next.reserve(ctx, 21, 0); !errors.Is(err, ErrBudget) {
		t.Fatalf("overdraft: %v", err)
	}
	if err := next.reserve(ctx, -1, 0); err == nil {
		t.Fatal("negative reservation")
	}
	if err := next.reserve(ctx, 20, 100000); err != nil {
		t.Fatalf("exact limit %v", err)
	}
	if err := next.reserve(ctx, 1, 0); !errors.Is(err, ErrBudget) {
		t.Fatalf("overspent %v", err)
	}
	if err := next.finish(ctx, "inconclusive", "budget exhausted"); err != nil {
		t.Fatal(err)
	}
	if err := old.finish(ctx, "concluded", ""); !errors.Is(err, ErrFence) {
		t.Fatalf("stale owner settled: %v", err)
	}
}

func TestWrongScopeAndExpiry(t *testing.T) {
	c, id := fixture(t)
	ctx := context.Background()
	if ep, err := c.claim(ctx, id+10); ep != nil || err != nil {
		t.Fatalf("phantom %+v %v", ep, err)
	}
	ep, err := c.claim(ctx, id)
	if ep == nil || err != nil {
		t.Fatalf("claim %+v %v", ep, err)
	}
	if err = ep.finish(ctx, "waiting_observation", "need samples"); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Pool.Exec(ctx, `UPDATE sage.review_investigation SET deadline=now()
  WHERE run_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if err = c.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := Latest(ctx, c.Pool, c.Database)
	if err != nil || v.State != "expired" {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestDisabledStopsPendingWork(t *testing.T) {
	c, id := fixture(t)
	ctx := context.Background()
	ep, err := c.claim(ctx, id)
	if err != nil || ep == nil {
		t.Fatalf("claim %v %v", ep, err)
	}
	if err = ep.finish(ctx, "waiting_observation", "need history"); err != nil {
		t.Fatal(err)
	}
	c.Config.Review.Enabled = false
	if err = c.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := Latest(ctx, c.Pool, c.Database)
	if err != nil || v.State != "cancelled" || v.NextWake != nil ||
		v.Observation == nil || v.Observation.State != "cancelled" {
		t.Fatalf("pending after disable: %+v %v", v, err)
	}
}

func TestResumeCannotChangePolicyOrRecharge(t *testing.T) {
	c, id := fixture(t)
	ctx := context.Background()
	c.Model.ModelName = "original"
	ep, err := c.claim(ctx, id)
	if err != nil || ep == nil {
		t.Fatalf("claim %v %v", ep, err)
	}
	if err = ep.reserve(ctx, 4, 1000); err != nil {
		t.Fatal(err)
	}
	if err = ep.finish(ctx, "waiting_observation", "need history"); err != nil {
		t.Fatal(err)
	}
	c.Model.ModelName = "another"
	c.Config.Review.DeepReview.MaxToolCalls = 40
	if err = Control(ctx, c.Pool, c.Database, id, "resume"); err != nil {
		t.Fatal(err)
	}
	if err = c.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := Latest(ctx, c.Pool, c.Database)
	if err != nil || v.State != "inconclusive" || v.Observation.State != "inconclusive" ||
		v.RemainingCalls != 16 || v.RemainingTokens != 99000 || v.Reason == "" || v.NextWake != nil {
		t.Fatalf("resume under altered model: %+v %v", v, err)
	}
}

func TestQueuedReviewCancellationDoesNotSpend(t *testing.T) {
	c, id := fixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	for range cap(reviewSlots) {
		reviewSlots <- struct{}{}
		defer func() { <-reviewSlots }()
	}
	cancel()
	if err := c.Run(ctx, rubric.Outcome{RunID: id}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled queue: %v", err)
	}
	if v, err := Latest(context.Background(), c.Pool, c.Database); err != nil || v != nil {
		t.Fatalf("queued review claimed or spent: %+v %v", v, err)
	}
}
