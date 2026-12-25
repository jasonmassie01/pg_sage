package coordinator

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/review/rubric"
)

func blockedPilot(t *testing.T, allowed bool, budget int) (*Coordinator, int64, func()) {
	t.Helper()
	c, id := pilotDatabase(t)
	c.Config.Review.DeepReview.ProposalsEnabled = allowed
	if budget > 0 {
		c.Config.Review.DeepReview.MaxToolCalls = budget
	}
	ctx := t.Context()
	block, err := c.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := func() {
		if err := block.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("release deployment lock %v", err)
		}
	}
	t.Cleanup(release)
	const hold = `LOCK TABLE public.pilot_ops IN SHARE UPDATE EXCLUSIVE MODE`
	if _, err = block.Exec(ctx, hold); err != nil {
		t.Fatal(err)
	}
	if err = c.Run(ctx, rubric.Outcome{RunID: id}); err != nil {
		t.Fatal(err)
	}
	return c, id, release
}

func lockDue(t *testing.T, c *Coordinator, id int64) *View {
	t.Helper()
	before := readEpisode(t, c, id, "queued")
	if !before.HasLockCheckReceipt() {
		t.Fatal("queued review lost the matching discovery and scheduling receipts")
	}
	p := before.Discovery.Pilot
	if p == nil || !p.BlockedByLock() || p.Proposal != nil || before.Plan != nil ||
		before.NextWake == nil || before.NextWake.Before(time.Now().Add(3*time.Minute)) ||
		before.NextWake.After(time.Now().Add(6*time.Minute)) || before.RemainingCalls < 2 ||
		before.Observation != nil || before.Usage.Runs != 0 {
		t.Fatalf("invalid lock recheck request %+v", before)
	}
	if err := c.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	if early := readEpisode(t, c, id, "queued"); early.Revision != before.Revision ||
		early.RemainingCalls != before.RemainingCalls {
		t.Fatalf("premature work %+v", early)
	}
	tag, err := c.Pool.Exec(t.Context(), `UPDATE sage.review_investigation
		SET next_wake=now() WHERE run_id=$1 AND state='queued'`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make recheck due %v %v", tag, err)
	}
	return before
}

func assertNoEffect(t *testing.T, c *Coordinator, requests, plans int) {
	t.Helper()
	var n, p int
	var idle bool
	err := c.Pool.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM sage.review_stage_run WHERE stage='lock_recheck'),
		(SELECT count(*) FROM sage.plan),
		NOT EXISTS(SELECT FROM sage.action_log)
		AND NOT EXISTS(SELECT FROM sage.action_queue)
		AND NOT EXISTS(SELECT FROM sage.plan_approval)
		AND NOT EXISTS(SELECT FROM sage.review_model_run)
		AND to_regclass('public.pilot_ops_region') IS NULL`).Scan(&n, &p, &idle)
	if err != nil || !idle || n != requests || p != plans {
		t.Fatalf("rechecks=%d plans=%d idle=%t err=%v", n, p, idle, err)
	}
}

func TestLockRecheckAfterHandoffNeedsFreshEvidenceAndHumanApproval(t *testing.T) {
	c, id, release := blockedPilot(t, true, 0)
	release()
	before := lockDue(t, c, id)
	assertNoEffect(t, c, 1, 0)
	// Two leaders arrive together after a deploy. Neither can replay the model.
	var wg sync.WaitGroup
	for _, owner := range []string{"second", "third"} {
		next := *c
		next.Owner = owner
		wg.Go(func() {
			if err := next.Resume(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	after := readEpisode(t, c, id, "concluded")
	if after.Plan == nil || after.Plan.Status != "proposed" ||
		after.Plan.ActionID != nil || after.Plan.QueueID != nil ||
		after.NextWake != nil || after.Revision != before.Revision+1 ||
		after.RemainingCalls != before.RemainingCalls-2 ||
		after.RemainingTokens != before.RemainingTokens || !bytes.Equal(before.Report, after.Report) ||
		after.Discovery.Pilot == nil || after.Discovery.Pilot.Proposal == nil ||
		after.Discovery.QueryID != before.Discovery.QueryID {
		t.Fatalf("lost the one matching pending proposal %+v", after)
	}
	assertNoEffect(t, c, 1, 1)
}

func TestLockRecheckIsBoundedWhenDeploymentStaysOpen(t *testing.T) {
	c, id, release := blockedPilot(t, true, 0)
	before := lockDue(t, c, id)
	if err := c.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	release()
	if err := c.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	v := readEpisode(t, c, id, "concluded")
	if v.Plan != nil || v.Discovery.Pilot == nil || !v.Discovery.Pilot.BlockedByLock() ||
		v.NextWake != nil || before.Revision+1 != v.Revision {
		t.Fatalf("repeated or lost the lock refusal %+v", v)
	}
	assertNoEffect(t, c, 1, 0)
}

func TestLockRecheckDoesNotTransferToDifferentEvidence(t *testing.T) {
	for _, tc := range []struct{ name, edit string }{
		{"OID", `ALTER TABLE public.pilot_ops RENAME TO retired;
			CREATE TABLE public.pilot_ops(region text)`},
		{"epoch", `UPDATE sage.query_rollup_hourly SET epoch_break=true`},
		{"measurement", `UPDATE sage.query_rollup_hourly SET calls=101`},
		{"retired", `UPDATE sage.findings SET status='resolved' WHERE category='missing_index'`},
		{"scope", `UPDATE sage.review_investigation SET history_id=123`},
		{"no proof", `UPDATE sage.review_stage_run SET output='{}' WHERE stage='lock_recheck'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, id, release := blockedPilot(t, true, 0)
			release()
			lockDue(t, c, id)
			if _, err := c.Pool.Exec(t.Context(), tc.edit); err != nil {
				t.Fatal(err)
			}
			if err := c.Resume(t.Context()); err != nil {
				t.Fatal(err)
			}
			v := readEpisode(t, c, id, "inconclusive")
			if v.Plan != nil || v.NextWake != nil || v.Reason == "" ||
				v.Discovery.Pilot != nil && v.Discovery.Pilot.Proposal != nil {
				t.Fatalf("unexpected retry after %s %+v", tc.name, v)
			}
			assertNoEffect(t, c, 1, 0)
		})
	}
}

func TestLockRecheckRequiresBudgetPolicyAndActiveRun(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		budget  int
	}{
		{"advisory", false, 20}, {"one call left", true, 11},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, id, _ := blockedPilot(t, tc.enabled, tc.budget)
			v := readEpisode(t, c, id, "concluded")
			if v.NextWake != nil || v.Plan != nil || v.Discovery.Pilot == nil ||
				!strings.Contains(v.Discovery.Pilot.Decision, "lock") {
				t.Fatalf("unapproved follow-up %+v", v)
			}
			assertNoEffect(t, c, 0, 0)
		})
	}
	c, id, release := blockedPilot(t, true, 0)
	lockDue(t, c, id)
	if err := Control(t.Context(), c.Pool, c.Database, id, "cancel"); err != nil {
		t.Fatal(err)
	}
	release()
	if err := c.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	v := readEpisode(t, c, id, "cancelled")
	if v.NextWake != nil || v.Plan != nil {
		t.Fatalf("cancel failed %+v", v)
	}
	assertNoEffect(t, c, 1, 0)
}
