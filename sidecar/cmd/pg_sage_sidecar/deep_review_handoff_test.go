package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// Stop at the grade commit, before the scheduled worker has made any reads.
// A replacement leader must find exactly one episode without grading again.
func TestDeepReviewRecoversCommittedGrade(t *testing.T) {
	ctx := t.Context()
	rt := reviewRuntime(t, ctx, "deep_handoff", true)
	rt.cfg.Review.DeepReview.Enabled = true
	runner := rt.reviewTriggerReviewer().(rubricReviewer).base
	out, err := runner.Run(ctx, rubric.KindReview, []string{"calendar"})
	if err != nil {
		t.Fatal(err)
	}
	db, p := rt.spec.Name, rt.spec.Pool
	v, err := coordinator.ByID(ctx, p, db, out.RunID)
	if err != nil || v == nil || v.State != "queued" || v.Pack != "" || len(v.Stages) != 1 ||
		v.Stages[0].Name != "grade" || v.Stages[0].State != "done" {
		t.Fatalf("grade committed without a recoverable episode: %+v %v", v, err)
	}
	var unclaimed bool
	err = p.QueryRow(ctx, `SELECT revision=1 AND owner<>'' AND lease_until<=now()
  AND next_wake IS NULL AND remaining_calls=$2 AND remaining_tokens=$3
  FROM sage.review_investigation WHERE run_id=$1`, out.RunID,
		rt.cfg.Review.DeepReview.MaxToolCalls, rt.cfg.Review.DeepReview.MaxTokens).Scan(&unclaimed)
	if err != nil || !unclaimed {
		t.Fatalf("unclaimed grade spent or held work: %v, %v", unclaimed, err)
	}
	errs := make(chan error, 2)
	for _, owner := range []string{"replacement-a", "replacement-b"} {
		c := rt.deepCoordinator()
		c.Owner = owner
		go func() { errs <- c.Resume(ctx) }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	v, err = coordinator.Latest(ctx, p, db)
	if err != nil || v == nil || v.RunID != out.RunID || v.State != "waiting_observation" ||
		v.Pack == "" || v.Revision != 2 {
		t.Fatalf("failed to recover one investigation: %+v %v", v, err)
	}
	assertDeepStages(t, v)
	checkOverlappingGrade(t, ctx, rt, out.RunID)
}

func checkOverlappingGrade(t *testing.T, ctx context.Context, rt *databaseRuntime, first int64) {
	t.Helper()
	runner := rt.reviewTriggerReviewer().(rubricReviewer).base
	out, err := runner.Run(ctx, rubric.KindReview, []string{"pre_upgrade"})
	if err != nil {
		t.Fatal(err)
	}
	db, p := rt.spec.Name, rt.spec.Pool
	v, err := coordinator.ByID(ctx, p, db, out.RunID)
	if err != nil || v == nil || v.State != "inconclusive" ||
		!strings.Contains(v.Reason, "active") || v.RemainingCalls != 0 || len(v.Stages) != 1 {
		t.Fatalf("overlap lost its disposition: %+v %v", v, err)
	}
	active, err := coordinator.Latest(ctx, p, db)
	if err != nil || active == nil || active.RunID != first {
		t.Fatalf("overlap hid the current investigation: %+v %v", active, err)
	}
	var grades, episodes, claims int
	err = p.QueryRow(ctx, `SELECT
   (SELECT count(*) FROM sage.review_run WHERE database_name=$1),
   (SELECT count(*) FROM sage.review_investigation WHERE database_name=$1),
   (SELECT count(*) FROM sage.review_stage_run WHERE run_id=$2 AND stage='grade')`,
		db, first).Scan(&grades, &episodes, &claims)
	if err != nil || grades != 2 || episodes != 2 || claims != 1 {
		t.Fatalf("grades=%d receipts=%d first-grade stages=%d: %v", grades, episodes, claims, err)
	}
}

func TestDeepReviewHandoffFailureDoesNotCommitGrade(t *testing.T) {
	ctx := t.Context()
	rt := reviewRuntime(t, ctx, "deep_handoff_fault", true)
	rt.cfg.Review.DeepReview.Enabled = true
	p := rt.spec.Pool
	_, err := p.Exec(ctx, `ALTER TABLE sage.review_investigation
   ADD CONSTRAINT simulate_queue_failure CHECK (false)`)
	if err != nil {
		t.Fatal(err)
	}
	runner := rt.reviewTriggerReviewer().(rubricReviewer).base
	out, err := runner.Run(ctx, rubric.KindReview, []string{"calendar"})
	if err == nil || !strings.Contains(err.Error(), "simulate_queue_failure") || out.RunID == 0 {
		t.Fatalf("expected transactional enqueue failure: run=%d err=%v", out.RunID, err)
	}
	var state string
	var dims int
	err = p.QueryRow(ctx, `SELECT status,(SELECT count(*) FROM sage.review_grade
   WHERE run_id=r.id) FROM sage.review_run r WHERE id=$1`, out.RunID).Scan(&state, &dims)
	if err != nil || state != "failed" || dims != 0 {
		t.Fatalf("state %s dimensions %d: %v", state, dims, err)
	}
}

func TestDeepReviewRecoveryReadsOnlyItsOwnGrade(t *testing.T) {
	ctx := t.Context()
	rt := reviewRuntime(t, ctx, "deep_grade_identity", true)
	runner := rt.reviewTriggerReviewer().(rubricReviewer).base
	out, err := runner.Run(ctx, rubric.KindReview, []string{"calendar"})
	if err != nil {
		t.Fatal(err)
	}
	g, err := runner.Store.GradeByID(ctx, rt.spec.Name, out.RunID)
	if err != nil || g == nil || len(g.Dimensions) == 0 ||
		len(g.Dimensions) != len(out.Grade.Dimensions) || g.RubricVersion != out.Grade.RubricVersion {
		t.Fatalf("lost persisted dimensions: %+v %v", g, err)
	}
	if g, err = runner.Store.GradeByID(ctx, "another", out.RunID); err != pgx.ErrNoRows || g != nil {
		t.Fatalf("out-of-scope grade: %+v %v", g, err)
	}
	rt.cfg.Review.DeepReview.Enabled = true
	if err := rt.deepCoordinator().Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if v, err := coordinator.Latest(ctx, rt.spec.Pool, rt.spec.Name); err != nil || v != nil {
		t.Fatalf("old rubric-only run acquired authority: %+v %v", v, err)
	}
}
