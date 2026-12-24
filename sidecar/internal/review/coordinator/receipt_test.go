package coordinator

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// Exercise a claim transition with no dependency on a model or wall-clock sleeps.
// Fencing is tested by attempting to append from the prior owner after resume.
func TestReviewReceiptTracksTheActualAttempt(t *testing.T) {
	ctx := t.Context()
	c, id := fixture(t)
	ep, err := c.claim(ctx, id)
	if err != nil || ep == nil {
		t.Fatalf("claim: %v", err)
	}
	start := time.Now().UTC().Add(-time.Second)
	if err = ep.stage(ctx, start, "history_1", "partial", "no prior samples", nil); err != nil {
		t.Fatal(err)
	}
	if err = ep.finish(ctx, "waiting_observation", "insufficient hours"); err != nil {
		t.Fatal(err)
	}
	if err = Control(ctx, c.Pool, c.Database, id, "resume"); err != nil {
		t.Fatal(err)
	}
	c.Owner = "second"
	next, err := c.claim(ctx, 0)
	if err != nil || next == nil || next.Revision <= ep.Revision {
		t.Fatalf("reclaim %+v: %v", next, err)
	}
	if err = ep.stage(ctx, start, "probe_1", "done", "", 1); !errors.Is(err, ErrFence) {
		t.Fatalf("stale owner appended a receipt: %v", err)
	}
	checkStageAttempt(t, c, id, ep.Revision, "partial")
	if err = next.stage(ctx, start, "history_1", "done", "", 2); err != nil {
		t.Fatal(err)
	}
	checkStageAttempt(t, c, id, next.Revision, "done")
	var attempts int
	err = c.Pool.QueryRow(ctx, `SELECT count(*) FROM sage.review_stage_run
  WHERE run_id=$1 AND stage='history_1'`, id).Scan(&attempts)
	if err != nil || attempts != 2 {
		t.Fatalf("lost prior evidence: %d %v", attempts, err)
	}
	var intact bool
	err = c.Pool.QueryRow(ctx, `SELECT
  count(*) FILTER (WHERE attempt=$2 AND owner='leader' AND state='partial'
    AND output='null'::jsonb AND reason='no prior samples')=1
  AND count(*) FILTER (WHERE attempt=$3 AND owner='second' AND state='done'
    AND output='2'::jsonb AND reason='')=1
  FROM sage.review_stage_run WHERE run_id=$1 AND stage='history_1'`,
		id, ep.Revision, next.Revision).Scan(&intact)
	if err != nil || !intact {
		t.Fatalf("attempt ownership or evidence changed: intact=%v err=%v", intact, err)
	}
}

func checkStageAttempt(t *testing.T, c *Coordinator, id, revision int64, state string) {
	t.Helper()
	v, err := ByID(t.Context(), c.Pool, c.Database, id)
	if err != nil || v == nil || len(v.Stages) != 1 {
		t.Fatalf("read stages: %+v %v", v, err)
	}
	s := v.Stages[0]
	ref := fmt.Sprintf("review/%d/%d/history_1", id, revision)
	if s.Ref != ref || s.Attempt != revision || s.State != state || s.StartedAt.IsZero() ||
		s.FinishedAt.Before(s.StartedAt) || s.ElapsedMS != s.FinishedAt.Sub(s.StartedAt).Milliseconds() {
		t.Fatalf("wrong evidence identity or duration: %+v", s)
	}
}
