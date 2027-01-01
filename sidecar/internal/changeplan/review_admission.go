package changeplan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/store"
)

var errReviewExpired = errors.New("review proposal expired")
var errReviewBusy = errors.New("wait for conflicting table locks to clear")

const currentBinding = `/* pg_sage */ SELECT b.run_id,b.database_name,b.revision,b.binding_hash,
 b.finding_id,b.expires_at,b.expires_at>clock_timestamp()
 FROM sage.review_proposal b JOIN sage.review_plan rp
 ON rp.run_id=b.run_id AND rp.plan_id=b.plan_id AND rp.plan_hash=b.plan_hash
 JOIN sage.plan_step_origin o ON o.run_id=b.run_id AND o.plan_id=b.plan_id
 AND o.step_id=$3 AND o.origin='generator' AND o.origin_ref=$4
 WHERE b.plan_id=$1 AND b.plan_hash=$2 AND b.physical_database=current_database()
 AND b.database_oid=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())`

// Only the review read path may construct this evidence. Verify it even
// when the rows still have the hash that a person approved.
func (s *Store) reviewProof(ctx context.Context, tx pgx.Tx, p Plan,
	database string, claimed bool) (*reviewReceipt, error) {
	switch {
	case !s.reviewPilot:
		return nil, errors.New("review pilot is disabled")
	case len(p.Steps) != 1:
		return nil, errors.New("a review plan has exactly one step")
	case !p.reviewPilot():
		return nil, errors.New("the plan is not a review proposal")
	case p.PlanHash != PlanHash(p):
		return nil, errors.New("the plan no longer matches its hash")
	}
	var run, finding int64
	var scope, revision, binding string
	var expires time.Time
	var fresh bool
	err := tx.QueryRow(ctx, currentBinding, p.ID, p.PlanHash, p.Steps[0].ID, p.OriginRef).
		Scan(&run, &scope, &revision, &binding, &finding, &expires, &fresh)
	if err != nil {
		return nil, fmt.Errorf("read the current review binding: %w", err)
	}
	if !fresh {
		return nil, errReviewExpired
	}
	if database != "" && scope != database {
		return nil, errors.New("wrong review database")
	}
	r, err := s.reviewReceipt(ctx, tx, scope, run, claimed)
	if err != nil {
		return nil, err
	}
	if r == nil || r.Finding != finding || r.Measurement.Pilot.Revision != revision ||
		!expires.Equal(r.Expires) || reviewPrefix+binding != p.CreatedBy {
		return nil, errors.New("review proposal no longer matches the receipt")
	}
	expected, err := s.deriveReview(ctx, tx, r, p.PlanHash)
	if err != nil {
		return nil, err
	}
	if p.PlanHash != expected.PlanHash || p.Model != "" || p.PromptVersion != "" {
		return nil, errors.New("review proposal no longer matches the approved evidence")
	}
	if err = r.verifyAttribution(ctx, tx, p, expected.Steps[0]); err != nil {
		return nil, err
	}
	if r.locked {
		return nil, errReviewBusy
	}
	return r, nil
}

// Only a still-approved, unstarted plan can wait for maintenance. The
// receipt, target, attribution and actor are all rechecked on each tick.
func (e *Engine) reviewStartReady(ctx context.Context, tx pgx.Tx, p Plan) (bool, error) {
	_, err := e.reviewStore().reviewProof(ctx, tx, p, e.cfg.Database, false)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, errReviewBusy) || p.Status != StatusApproved {
		return false, e.voidReview(ctx, tx, p, err)
	}
	if _, err := e.reviewApprover(ctx, tx, p); err != nil {
		return false, e.voidReview(ctx, tx, p, err)
	}
	e.cfg.LogFn("plan", "plan %d waits: %s", p.ID, err)
	return false, nil
}

func (r *reviewReceipt) verifyAttribution(ctx context.Context, tx pgx.Tx, p Plan, step Step) error {
	// Bind JSON text: struct arguments have no encoding without a prepared
	// statement (exec or simple protocol mode).
	prediction, err := planJSON(r.Measurement.Pilot.Proposal)
	if err != nil {
		return fmt.Errorf("encode review prediction: %w", err)
	}
	measurement, err := planJSON(step)
	if err != nil {
		return fmt.Errorf("encode review measurement: %w", err)
	}
	var ok bool
	err = tx.QueryRow(ctx, `/* pg_sage */ SELECT EXISTS(
 SELECT FROM sage.plan_step_origin o WHERE o.step_id=$1 AND o.plan_id=$2 AND o.run_id=$3
 AND o.prediction=$4::jsonb AND o.measurement=$5::jsonb AND o.evidence_ids=$6)`,
		p.Steps[0].ID, p.ID, r.Run, prediction, measurement, r.citations(step)).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("the review evidence, prediction or measurement changed")
	}
	return nil
}

func (s *Store) checkApproval(ctx context.Context, tx pgx.Tx, p Plan) error {
	if p.Status == StatusProposed && p.hasUpgradeSource() && p.PauseReason != "" {
		return fmt.Errorf("%w: %s", ErrNotApprovable, p.PauseReason)
	}
	if err := verifyActionIdentity(p, 0, ErrNotApprovable); err != nil {
		return err
	}
	if !p.reviewPilot() {
		return nil
	}
	_, err := s.reviewProof(ctx, tx, p, s.reviewScope, false)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotApprovable, err)
	}
	return nil
}

func (e *Engine) reviewStore() *Store {
	return NewStore(e.cfg.Pool).WithReviewPilot(e.cfg.ReviewPilotEnabled && e.cfg.Database != "").
		WithCaps(e.cfg.Caps)
}

func (e *Engine) reviewMetadata(ctx context.Context, p Plan,
	m *store.ActionProposalMetadata, approver int) error {
	return e.inTx(ctx, func(tx pgx.Tx) error {
		current, err := lockPlan(ctx, tx, p.ID)
		if err != nil {
			return err
		}
		if len(p.Steps) != 1 || current.PlanHash != p.PlanHash ||
			current.Status != StatusRunning ||
			len(current.Steps) != 1 || current.Steps[0].ID != p.Steps[0].ID {
			return ErrNotEngineRun
		}
		if err = verifyOn(ctx, tx, current.ID); err != nil {
			return err
		}
		p = current
		r, err := e.reviewStore().reviewProof(ctx, tx, p, e.cfg.Database, false)
		if err != nil {
			return err
		}
		if err = e.checkReviewApprover(ctx, tx, current, approver); err != nil {
			return err
		}
		m.ProposedBy = p.OriginRef
		m.PreconditionHash = r.Measurement.Pilot.Revision
		m.ExpiresAt = &r.Expires
		m.RecommendationID = r.Head.ID
		m.RecommendationRevision = r.Head.Revision
		m.ContentHash = r.Head.Hash
		return nil
	})
}

// Pin the decision before approving even the queue row. The decision
// transaction compares the whole immutable reference after locking the row.
func (e *Engine) approveQueue(ctx context.Context, p Plan, s Step, id, approver int) (
	*store.QueuedAction, error) {
	if p.reviewPilot() {
		var m store.ActionProposalMetadata
		if err := e.reviewMetadata(ctx, p, &m, approver); err != nil {
			return nil, err
		}
		if s.FindingID == nil {
			return nil, ErrNotEngineRun
		}
		expected := store.QueuedAction{ID: id, DatabaseID: p.DatabaseID, FindingID: int(*s.FindingID),
			ProposedSQL: s.ProposedSQL, RollbackSQL: s.RollbackSQL, ActionRisk: stepRisk(s),
			ActionType: s.ActionType, IdentityKey: PlanStepKey(p.ID, s.ID), ProposedBy: m.ProposedBy,
			PolicyDecision: executor.PolicyDecisionQueueApproval, PreconditionHash: m.PreconditionHash,
			ContentHash: m.ContentHash, ExpiresAt: *m.ExpiresAt}
		if m.RecommendationID > 0 {
			expected.RecommendationID = &m.RecommendationID
			expected.RecommendationRevision = &m.RecommendationRevision
		}
		ctx = store.WithExpectedProposal(ctx, expected.ProposalRef())
	}
	return e.actions.ApproveExpecting(ctx, id, approver, s.ProposedSQL)
}

func (r *reviewReceipt) matches(p Plan, q store.QueuedAction) bool {
	if q.PreconditionHash != r.Measurement.Pilot.Revision || q.ProposedBy != p.OriginRef ||
		!q.ExpiresAt.Equal(r.Expires) || q.ContentHash != r.Head.Hash || q.Status != "approved" ||
		q.FindingID != int(r.Finding) || q.DecidedBy == nil || *q.DecidedBy <= 0 {
		return false
	}
	if r.Head.ID == 0 {
		return q.RecommendationID == nil && q.RecommendationRevision == nil
	}
	return q.RecommendationID != nil && *q.RecommendationID == r.Head.ID &&
		q.RecommendationRevision != nil && *q.RecommendationRevision == r.Head.Revision
}

// The executor calls this inside its target lease, after the recommendation
// claim, immediately before its durable execution attempt. A resumed step
// uses the same checks as an uninterrupted one.
func (e *Engine) reviewPreflight(ctx context.Context, expected Plan, q store.QueuedAction,
	approver int) error {
	if !e.cfg.Leader() || e.stopPause(ctx) != "" {
		return errors.New("review worker lost admission")
	}
	return e.inTx(ctx, func(tx pgx.Tx) error {
		p, err := lockPlan(ctx, tx, expected.ID)
		if err != nil {
			return err
		}
		if p.Status != StatusRunning || p.PlanHash != expected.PlanHash {
			return ErrNotEngineRun
		}
		if err = verifyOn(ctx, tx, p.ID); err != nil {
			return err
		}
		r, err := e.reviewStore().reviewProof(ctx, tx, p, e.cfg.Database, true)
		if err != nil {
			return err
		}
		if !r.matches(p, q) || *q.DecidedBy != approver {
			return ErrNotEngineRun
		}
		st := p.Steps[0]
		if st.Runtime.State != StateRunning || st.Runtime.QueueID == nil ||
			*st.Runtime.QueueID != int64(q.ID) || q.IdentityKey != PlanStepKey(p.ID, st.ID) {
			return ErrNotEngineRun
		}
		coverage, err := coverageNow(ctx, tx, p, st, nil)
		if err != nil {
			return err
		}
		if !coverage.Covered {
			return ErrNotApproved
		}
		if err = checkCapsIn(ctx, tx, e.cfg.Caps, p); err != nil {
			return err
		}
		if err = e.liveReviewClaim(ctx, tx, p, q, approver); err != nil {
			return err
		}
		return e.checkReviewApprover(ctx, tx, p, approver)
	})
}

func (e *Engine) liveReviewClaim(ctx context.Context, tx pgx.Tx, p Plan, q store.QueuedAction,
	approver int) error {
	var ok bool
	err := tx.QueryRow(ctx, `/* pg_sage */ SELECT EXISTS(
 SELECT FROM sage.plan_step st JOIN sage.action_queue a ON a.id=st.queue_id
 WHERE st.id=$1 AND st.state='running' AND st.claimed_by=$2 AND st.claimed_until>clock_timestamp()
 AND a.id=$3 AND a.status='approved' AND a.decided_by=$4 AND a.expires_at>clock_timestamp()
 AND a.expires_at=$5 AND a.precondition_hash=$6 AND a.proposed_by=$7 AND a.identity_key=$8
 AND a.proposed_sql=st.proposed_sql AND a.rollback_sql=st.rollback_sql
 AND a.action_type=st.action_type AND a.finding_id=st.finding_id AND a.action_log_id IS NULL
 AND a.recommendation_id IS NOT DISTINCT FROM $9
 AND a.recommendation_revision IS NOT DISTINCT FROM $10
 AND coalesce(a.content_hash,'')=$11 AND a.database_id IS NOT DISTINCT FROM $12)`,
		p.Steps[0].ID, e.cfg.Owner, q.ID, approver, q.ExpiresAt, q.PreconditionHash, p.OriginRef,
		q.IdentityKey, q.RecommendationID, q.RecommendationRevision, q.ContentHash,
		p.DatabaseID).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotEngineRun
	}
	return nil
}

func (e *Engine) expireReviews(ctx context.Context) error {
	return e.inTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `/* pg_sage */ SELECT p.id FROM sage.plan p
 JOIN sage.review_proposal b ON b.plan_id=p.id
 JOIN sage.plan_step st ON st.plan_id=p.id AND st.ordinal=1
 WHERE b.expires_at<=now() AND p.status IN ('proposed','approved','running')
 AND st.state IN ('pending','awaiting_approval') AND st.queue_id IS NULL
 ORDER BY b.expires_at,p.id LIMIT 50 FOR UPDATE OF p SKIP LOCKED`)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		for _, id := range ids {
			p, err := loadPlan(ctx, tx, id)
			if err != nil {
				return err
			}
			if err = e.void(ctx, tx, p, errReviewExpired); err != nil {
				return err
			}
		}
		return nil
	})
}

var errReviewAdmission = errors.New("review no longer eligible before queue insertion")

// An interrupted insert may have committed. Only after the previous
// claim expires, inspect the queue using the same rules as a restart.
func (e *Engine) resumeReviewStart(p Plan, s Step) followUp {
	until := s.Runtime.ClaimedUntil
	if !p.reviewPilot() || s.Runtime.State != StateStarting ||
		(until != nil && until.After(e.cfg.Now())) {
		return nil
	}
	return func(ctx context.Context) error {
		_, err := e.resumeStep(ctx, p, s, &ResumeReport{})
		return err
	}
}

// A refused proof before insertion is terminal. Require the original
// start claim and absence of a detached queue row. A new owner or a
// committed insert must instead be reconciled by resume.
func (e *Engine) voidReviewStart(ctx context.Context, expected Plan, s Step, why error) error {
	return e.inTx(ctx, func(tx pgx.Tx) error {
		p, err := lockPlan(ctx, tx, expected.ID)
		if err != nil {
			return err
		}
		if p.Status != StatusRunning || p.PlanHash != expected.PlanHash ||
			len(p.Steps) != 1 || p.Steps[0].ID != s.ID || p.Steps[0].Runtime.QueueID != nil {
			return ErrStepMoved
		}
		var detached bool
		err = tx.QueryRow(ctx, `/* pg_sage */ SELECT EXISTS (SELECT FROM sage.action_queue
 WHERE identity_key=$1)`, PlanStepKey(p.ID, s.ID)).Scan(&detached)
		if err != nil {
			return err
		}
		if detached {
			return ErrStepMoved
		}
		w := stepWrite{requireClaim: true, reason: why.Error()}
		err = e.transitionTx(ctx, tx, p.ID, p.PlanHash, s.ID, StateStarting, StateFailed, w)
		if err != nil {
			return err
		}
		return e.void(ctx, tx, p, why)
	})
}
