package bridge_test

import (
	"context"
	"strings"
	"testing"
	"time"

	cp "github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
)

// The starting transaction commits, but the evidence is no longer eligible
// at the independent queue check. No item or effect exists to reconcile.
func TestReviewStartingDrift(t *testing.T) {
	f := review(t)
	l := f.propose(t)
	f.approve(t, l)
	f.exec(t, `CREATE FUNCTION public.close_issue() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
  UPDATE sage.findings SET status='resolved' WHERE category='query_regression';
  RETURN NEW;
 END $$;
 CREATE TRIGGER close_issue AFTER UPDATE OF state ON sage.plan_step
 FOR EACH ROW WHEN (NEW.state='starting') EXECUTE FUNCTION public.close_issue()`)
	now := time.Now()
	engine := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now)
	if err := engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.assertStartVoided(t, l.PlanID, "review_stale")
}

func (f *fixture) assertStartVoided(t *testing.T, id int64, reason string) {
	t.Helper()
	ctx := t.Context()
	p, err := f.store.Get(ctx, id)
	if err != nil || p.Status != cp.StatusVoided || len(p.Steps) != 1 ||
		p.Steps[0].Runtime.State != cp.StateFailed || p.Steps[0].Runtime.StateReason == "" ||
		p.Steps[0].Runtime.QueueID != nil {
		t.Fatalf("unsettled start: %+v %v", p, err)
	}
	l, err := bridge.Lookup(ctx, f.Pool, f.Database, f.id)
	if err != nil || l == nil || l.Reason != reason || l.Detail == "" || l.ActionID != nil {
		t.Fatalf("missing invalidation receipt: %+v %v", l, err)
	}
	f.assertIdle(t, 1)
}

const refuseEnqueue = `CREATE FUNCTION public.refuse_review() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'review queue temporarily unavailable'; END $$;
 CREATE TRIGGER refuse_review BEFORE INSERT ON sage.action_queue
 FOR EACH ROW EXECUTE FUNCTION public.refuse_review()`

func TestReviewStartingQueueRecovery(t *testing.T) {
	for _, mode := range []string{"same worker", "restart disabled", "expired", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			f := review(t)
			l := f.propose(t)
			f.approve(t, l)
			f.exec(t, refuseEnqueue)
			now := time.Now()
			engine := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now)
			if err := engine.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			f.exec(t, "DROP TRIGGER refuse_review ON sage.action_queue")
			f.assertWaiting(t, l.PlanID, 0)
			now = now.Add(cp.DefaultClaimLease + time.Second)
			reason := ""
			switch mode {
			case "restart disabled":
				reason = "review_stale"
				f.Config.Review.DeepReview.ProposalsEnabled = false
				engine = pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now)
			case "expired":
				reason = "review_expired"
				f.exec(t, "UPDATE sage.review_proposal SET expires_at=now()")
			case "revoked":
				reason = "no_live_approval"
				f.exec(t, `UPDATE sage.plan_approval SET voided_at=now(),void_reason='stop'`)
			}
			if err := engine.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			if reason != "" {
				f.assertStartVoided(t, l.PlanID, reason)
				return
			}
			f.assertAppliedOnce(t, l.PlanID)
		})
	}
}

// A queue insert committed, then attaching that row failed. Never blindly
// submit a second item or adopt it while another owner has a live claim.
func TestReviewStartingRecoversDetachedQueue(t *testing.T) {
	f, l, engine, now := detachedQueue(t)
	*now = now.Add(cp.DefaultClaimLease + time.Second)
	if err := engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.assertAppliedOnce(t, l.PlanID)
}

func TestReviewStartingRevokedDetachedQueue(t *testing.T) {
	f, l, engine, now := detachedQueue(t)
	f.exec(t, "UPDATE sage.plan_approval SET voided_at=now(),void_reason='stop'")
	*now = now.Add(cp.DefaultClaimLease + time.Second)
	if err := engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err := f.Pool.QueryRow(t.Context(), `SELECT EXISTS(
  SELECT FROM sage.plan p JOIN sage.plan_step s ON s.plan_id=p.id
  WHERE p.id=$1 AND p.status='halted' AND s.state='halted'
  AND s.state_reason LIKE '%no live approval%')
  AND (SELECT count(*) FROM sage.action_queue WHERE status='pending')=1
  AND NOT EXISTS(SELECT FROM sage.execution_attempt)
  AND NOT EXISTS(SELECT FROM sage.action_log)
  AND to_regclass('public.pilot_ops_region') IS NULL`, l.PlanID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("detached work not parked: %v %v", ok, err)
	}
}

func detachedQueue(t *testing.T) (*fixture, *bridge.Link, *cp.Engine, *time.Time) {
	t.Helper()
	f := review(t)
	l := f.propose(t)
	f.approve(t, l)
	f.exec(t, `CREATE FUNCTION public.refuse_attachment() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'cannot attach queue'; END $$;
 CREATE TRIGGER refuse_attachment BEFORE UPDATE OF state ON sage.plan_step
 FOR EACH ROW WHEN (NEW.state='queued') EXECUTE FUNCTION public.refuse_attachment()`)
	now := time.Now()
	engine := pilotfixture.Engine(t, f.Pool, f.Config, f.Database, &now)
	err := engine.Tick(t.Context())
	if err == nil || !strings.Contains(err.Error(), "cannot attach queue") {
		t.Fatalf("missing attachment failure: %v", err)
	}
	f.exec(t, `DROP TRIGGER refuse_attachment ON sage.plan_step;
 UPDATE sage.plan_step SET claimed_by='other'`)
	if err := engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.assertWaiting(t, l.PlanID, 1)
	return f, l, engine, &now
}

func (f *fixture) assertWaiting(t *testing.T, id int64, count int) {
	t.Helper()
	var ok bool
	err := f.Pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM sage.plan_step
  WHERE plan_id=$1 AND state='starting' AND queue_id IS NULL AND action_log_id IS NULL)
  AND (SELECT count(*) FROM sage.action_queue)=$2
  AND NOT EXISTS(SELECT FROM sage.execution_attempt)
  AND NOT EXISTS(SELECT FROM sage.action_log)
  AND to_regclass('public.pilot_ops_region') IS NULL`, id, count).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("unsafe wait on plan %d: %t %v", id, ok, err)
	}
}

func (f *fixture) assertAppliedOnce(t *testing.T, id int64) {
	t.Helper()
	var ok bool
	err := f.Pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT FROM sage.plan_step s
  JOIN sage.action_queue q ON q.id=s.queue_id
  JOIN sage.action_log l ON l.id=q.action_log_id AND l.id=s.action_log_id
  WHERE s.plan_id=$1 AND q.status='executed' AND q.precondition_hash=$2)
  AND (SELECT count(*) FROM sage.action_queue)=1 AND (SELECT count(*) FROM sage.action_log)=1
  AND to_regclass('public.pilot_ops_region') IS NOT NULL`, id, f.revision).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("unreconciled plan %d: %t %v", id, ok, err)
	}
}

func TestReviewRecoveryDisclosure(t *testing.T) {
	f := review(t)
	l := f.propose(t)
	p, err := f.store.Get(t.Context(), l.PlanID)
	if err != nil || len(p.Steps) != 1 || p.Steps[0].OnRegressed != cp.ActionRevertStep {
		t.Fatalf("recovery contract: %+v %v", p, err)
	}
	checkRecovery(t, l)
	f.approve(t, l)
	saved, err := bridge.Lookup(context.Background(), f.Pool, f.Database, f.id)
	if err != nil || saved == nil || saved.Status != "approved" || saved.Recovery != l.Recovery {
		t.Fatalf("approval lost the disclosed limits: %+v %v", saved, err)
	}
}

func checkRecovery(t *testing.T, l *bridge.Link) {
	t.Helper()
	parts := []string{"regression", "automatically", "only", "identity", "ownership", "cannot undo"}
	for _, part := range parts {
		if !strings.Contains(l.Recovery, part) {
			t.Errorf("missing %q in %q", part, l.Recovery)
		}
	}
}
