package main

import (
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/review/trigger"
)

// The route's request must use the production scheduler and the same
// observation, attribution and budget path as an ordinary investigation.
func TestReviewActivationDB_RealSchedulerAndObservation(t *testing.T) {
	ctx := t.Context()
	rt := reviewRuntime(t, ctx, "request_first", true)
	rt.cfg.Review.DeepReview.Enabled = true
	rt.cfg.Review.ModelPass = "off"
	rt.cfg.Review.MinIntervalHours = 2
	db, pool := rt.spec.Name, rt.spec.Pool
	queue := trigger.NewStore(pool)
	grade := rubric.Runner{Store: rubric.NewStore(pool), Rubric: rubric.V1(),
		Database: db, Loader: rt.reviewLoader()}
	out, err := grade.Run(ctx, rubric.KindGrade, nil)
	if err != nil || out.RunID <= 0 {
		t.Fatalf("first grade=%+v, %v", out, err)
	}
	if created, err := queue.RequestFirst(ctx, db, 19); !created || err != nil {
		t.Fatalf("first request=%v, %v", created, err)
	}
	pending, err := queue.Pending(ctx, db)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%+v, %v", pending, err)
	}
	due := pending[0].FiredAt.Add(2 * time.Hour)
	sched := rt.reviewScheduler(queue)
	sched.Now = func() time.Time { return due.Add(-time.Second) }
	if early, err := sched.Tick(ctx); err != nil || early.RunID != 0 {
		t.Fatalf("premature run=%+v, %v", early, err)
	}
	sched.Now = func() time.Time { return due }
	res, err := sched.Tick(ctx)
	if err != nil || res.RunID <= out.RunID {
		t.Fatalf("scheduled run=%+v, %v", res, err)
	}
	checkRequestedReview(t, rt, queue, res.RunID)
	if again, err := sched.Tick(ctx); err != nil || again.RunID != 0 {
		t.Fatalf("unexpected next run=%+v, %v", again, err)
	}
}

func checkRequestedReview(t *testing.T, rt *databaseRuntime, queue *trigger.Store, id int64) {
	t.Helper()
	ctx := t.Context()
	db, pool := rt.spec.Name, rt.spec.Pool
	v, err := coordinator.Latest(ctx, pool, db)
	if err != nil || v == nil || v.State != "waiting_observation" || v.RunID != id ||
		v.RemainingTokens != rt.cfg.Review.DeepReview.MaxTokens || v.Pack == "" {
		t.Fatalf("first investigation=%+v, %v", v, err)
	}
	assertDeepStages(t, v)
	why, err := queue.WhyNow(ctx, id)
	if err != nil || len(why) != 1 || why[0].Database != db || why[0].Key != "requested" ||
		why[0].Kind != trigger.KindEnrollment || why[0].Detail["requested_by"] != float64(19) {
		t.Fatalf("wrong attribution=%+v, %v", why, err)
	}
	created, err := queue.RequestFirst(ctx, db, 21)
	if created || !errors.Is(err, trigger.ErrFirstUnavailable) {
		t.Fatalf("observation accepted a second request=%v, %v", created, err)
	}
	checkResume(t, ctx, rt, v)
}

func TestReviewActivationDB_StopBetweenQueueAndRun(t *testing.T) {
	ctx := t.Context()
	rt := reviewRuntime(t, ctx, "request_stopped", true)
	rt.cfg.Review.DeepReview.Enabled = true
	rt.cfg.Review.ModelPass = "off"
	db, pool := rt.spec.Name, rt.spec.Pool
	queue := trigger.NewStore(pool)
	grade := rubric.Runner{Store: rubric.NewStore(pool), Rubric: rubric.V1(),
		Database: db, Loader: rt.reviewLoader()}
	if out, err := grade.Run(ctx, rubric.KindGrade, nil); err != nil || out.RunID <= 0 {
		t.Fatalf("grade=%+v, %v", out, err)
	}
	if created, err := queue.RequestFirst(ctx, db, 19); !created || err != nil {
		t.Fatalf("first request=%v, %v", created, err)
	}
	if err := executor.SetEmergencyStop(ctx, pool, true, "test"); err != nil {
		t.Fatal(err)
	}
	sched := rt.reviewScheduler(queue)
	sched.Now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if got, err := sched.Tick(ctx); err != nil || !got.Busy || got.RunID != 0 {
		t.Fatalf("request ignored emergency stop=%+v, %v", got, err)
	}
	if v, err := coordinator.Latest(ctx, pool, db); v != nil || err != nil {
		t.Fatalf("work spent while stopped=%+v, %v", v, err)
	}
	if pending, err := queue.Pending(ctx, db); err != nil ||
		len(pending) != 1 || pending[0].RunID != 0 || pending[0].Key != "requested" {
		t.Fatalf("request lost while stopped=%+v, %v", pending, err)
	}
	if err := executor.SetEmergencyStop(ctx, pool, false, "test"); err != nil {
		t.Fatal(err)
	}
	if got, err := sched.Tick(ctx); err != nil || got.Busy || got.RunID <= 0 {
		t.Fatalf("eligible request did not resume=%+v, %v", got, err)
	}
}
