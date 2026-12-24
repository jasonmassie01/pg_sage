package coordinator

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// Simulate a stop after consuming the retry allowance but before the fresh
// reads settle. Another leader must not perform a second automatic recheck.
func TestLockRecheckRestartRequiresUnusedReceipt(t *testing.T) {
	c, id, release := blockedPilot(t, true, 0)
	release()
	before := lockDue(t, c, id)
	ctx := t.Context()
	tag, err := c.Pool.Exec(ctx, `WITH waking AS (
		UPDATE sage.review_investigation SET state='investigating',revision=revision+1,
			lease_until=now()-interval '1 minute',remaining_calls=remaining_calls-2
			WHERE run_id=$1 RETURNING run_id, revision, owner
		)
		INSERT INTO sage.review_stage_run
		(run_id,stage,attempt,owner,state,reason,output,started_at)
		SELECT run_id,'lock_started',revision,owner,'done','two reads reserved','{}',now()
		FROM waking`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("fixture %v %v", tag, err)
	}
	c.Owner = "next-leader"
	if err = c.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	v := readEpisode(t, c, id, "inconclusive")
	if v.RemainingCalls != before.RemainingCalls-2 || v.Plan != nil || v.NextWake != nil {
		t.Fatalf("replayed automatic check %+v", v)
	}
	assertNoEffect(t, c, 1, 0)
}

func TestLockRefusalIdentifiesCountsWithoutDisclosingSessions(t *testing.T) {
	c, id, release := blockedPilot(t, false, 0)
	release()
	v := readEpisode(t, c, id, "concluded")
	p := v.Discovery.Pilot
	if p == nil || p.Proposal != nil || !p.BlockedByLock() {
		t.Fatalf("missing refusal %+v", p)
	}
	var view struct {
		Conflict struct {
			Target string `json:"target"`
			Held   int    `json:"held"`
			Queued int    `json:"queued"`
		} `json:"conflict"`
	}
	raw, err := json.Marshal(p)
	if err != nil || json.Unmarshal(raw, &view) != nil ||
		view.Conflict.Target != "public.pilot_ops" || view.Conflict.Held != 1 ||
		view.Conflict.Queued != 0 || strings.Contains(string(raw), "private literal") ||
		strings.Contains(string(raw), "pid") || strings.Contains(string(raw), "CREATE INDEX") {
		t.Fatalf("lock facts %v %v", view, err)
	}
	assertNoEffect(t, c, 0, 0)
}

func TestLockRecheckCannotResumeIfPolicyOrStatisticsChanged(t *testing.T) {
	c, id, release := blockedPilot(t, true, 0)
	release()
	lockDue(t, c, id)
	const change = `UPDATE sage.query_rollup_hourly SET rows=rows+1`
	if _, err := c.Pool.Exec(t.Context(), change); err != nil {
		t.Fatal(err)
	}
	if err := c.Run(t.Context(), rubric.Outcome{RunID: id}); err != nil {
		t.Fatal(err)
	}
	if v := readEpisode(t, c, id, "inconclusive"); v.Plan != nil || v.NextWake != nil {
		t.Fatalf("used stale contrast %+v", v)
	}
	assertNoEffect(t, c, 1, 0)
	c2, id2, release2 := blockedPilot(t, true, 0)
	release2()
	lockDue(t, c2, id2)
	c2.Config.Review.DeepReview.ProposalsEnabled = false
	if err := c2.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	if v := readEpisode(t, c2, id2, "inconclusive"); v.Plan != nil || v.NextWake != nil {
		t.Fatalf("retry ignored authority change %+v", v)
	}
	assertNoEffect(t, c2, 1, 0)
}
