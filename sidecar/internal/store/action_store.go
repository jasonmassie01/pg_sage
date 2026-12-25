package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/recommendation"
)

// QueuedAction represents a row from sage.action_queue.
type QueuedAction struct {
	PreconditionHash       string
	ID                     int
	DatabaseID             *int
	FindingID              int
	ProposedSQL            string
	RollbackSQL            string
	ActionRisk             string
	Status                 string // pending, scheduled, approved, rejected, expired, ...
	ProposedAt             time.Time
	DecidedBy              *int
	DecidedAt              *time.Time
	ExpiresAt              time.Time
	Reason                 string
	ActionType             string
	IdentityKey            string
	PolicyDecision         string
	Guardrails             []string
	AttemptCount           int
	LastAttemptAt          *time.Time
	CooldownUntil          *time.Time
	FailureFingerprint     string
	LastFailureFingerprint string
	VerificationStatus     string
	ShadowToilMinutes      int
	ActionLogID            *int64
	// RecommendationID, RecommendationRevision and ContentHash are the
	// recommendation revision this proposal was queued for (nil: legacy).
	RecommendationID       *int64
	RecommendationRevision *int
	ContentHash            string
	// ProposedVia and ProposedBy: how and by whom the item was proposed.
	ProposedVia string
	ProposedBy  string
	// PrincipalID is the agent whose request queued the item, or "".
	PrincipalID string
	// RevertsActionID is the action a "Revert action N" item reverts: an
	// automatic rollback the policy withheld (policy-05). nil otherwise.
	RevertsActionID *int64
	// ScheduledBy, ScheduledAt, RunAfter and WindowClosesAt describe an
	// approval scheduled for the next maintenance window (policy-04): who
	// approved it and when, when it may start and when that window closes
	// (nil: the window stays open past the planning scan). Nil otherwise.
	ScheduledBy    *int
	ScheduledAt    *time.Time
	RunAfter       *time.Time
	WindowClosesAt *time.Time
}

type ActionProposalMetadata struct {
	PreconditionHash   string
	ActionType         string
	IdentityKey        string
	PolicyDecision     string
	Guardrails         []string
	VerificationStatus string
	ShadowToilMinutes  int
	ExpiresAt          *time.Time
	// RecommendationID, RecommendationRevision and ContentHash pin the
	// queued proposal to one immutable recommendation revision (C04).
	RecommendationID       int64
	RecommendationRevision int
	ContentHash            string
	// ProposedVia and ProposedBy record how the item was proposed
	// ("ask_sage") and by whom; empty for pg_sage's own proposals.
	ProposedVia string
	ProposedBy  string
	// PrincipalID is the agent whose request queued the item ("" for
	// pg_sage's own and people's); its approved run is that agent's.
	PrincipalID string
	// RevertsActionID names the action a revert item reverts (0: none).
	RevertsActionID int64
}

// ActionStore handles CRUD for sage.action_queue.
type ActionStore struct {
	pool *pgxpool.Pool
}

// NewActionStore creates an ActionStore.
func NewActionStore(pool *pgxpool.Pool) *ActionStore {
	return &ActionStore{pool: pool}
}

// Propose adds an action to the queue. Returns the queue ID.
func (s *ActionStore) Propose(
	ctx context.Context,
	databaseID *int, findingID int,
	sql, rollbackSQL, risk string,
) (int, error) {
	return s.ProposeWithMetadata(
		ctx, databaseID, findingID, sql, rollbackSQL, risk,
		ActionProposalMetadata{},
	)
}

func (s *ActionStore) ProposeWithMetadata(
	ctx context.Context,
	databaseID *int, findingID int,
	sql, rollbackSQL, risk string,
	meta ActionProposalMetadata,
) (int, error) {
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	decision, bound := ctx.Value(queueDecisionKey{}).(int64)
	if !bound {
		return insertProposal(qctx, s.pool, databaseID, findingID, sql, rollbackSQL, risk, meta)
	}
	if decision <= 0 {
		return 0, errors.New("approval requires a recorded decision")
	}
	var id int
	err := pgx.BeginFunc(qctx, s.pool, func(tx pgx.Tx) error {
		var err error
		id, err = insertProposal(qctx, tx, databaseID, findingID, sql, rollbackSQL, risk, meta)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(qctx, `UPDATE sage.decision
			SET queue_id=$2,resolved_at=COALESCE(resolved_at,now())
			WHERE id=$1 AND queue_id IS NULL`, decision, id)
		if err != nil {
			return fmt.Errorf("link decision to question: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return errors.New("decision is missing or already linked")
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

type proposalWriter interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func insertProposal(qctx context.Context, q proposalWriter, databaseID *int,
	findingID int, sql, rollbackSQL, risk string, meta ActionProposalMetadata) (int, error) {
	var id int
	guardrails, err := json.Marshal(meta.Guardrails)
	if err != nil {
		return 0, fmt.Errorf("encoding action guardrails: %w", err)
	}
	err = q.QueryRow(qctx,
		`/* pg_sage */ INSERT INTO sage.action_queue
		    (database_id, finding_id, proposed_sql,
		     rollback_sql, action_risk, action_type,
		     identity_key, policy_decision, guardrails,
		     verification_status, shadow_toil_minutes, expires_at,
		     recommendation_id, recommendation_revision, content_hash,
		     proposed_via, proposed_by, principal_id, reverts_action_id, precondition_hash)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8,
		         $9::jsonb, COALESCE($10, 'not_started'),
		         $11, COALESCE($12, now() + INTERVAL '7 days'),
		         NULLIF($13::bigint, 0), NULLIF($14::int, 0), $15, $16, $17, $18,
		         NULLIF($19::bigint, 0), $20)
		 RETURNING id`,
		databaseID, findingID, sql,
		NilIfEmpty(rollbackSQL), risk,
		NilIfEmpty(meta.ActionType), NilIfEmpty(meta.IdentityKey),
		NilIfEmpty(meta.PolicyDecision), guardrails,
		NilIfEmpty(meta.VerificationStatus), meta.ShadowToilMinutes,
		meta.ExpiresAt, meta.RecommendationID, meta.RecommendationRevision,
		NilIfEmpty(meta.ContentHash), NilIfEmpty(meta.ProposedVia),
		NilIfEmpty(meta.ProposedBy), NilIfEmpty(meta.PrincipalID), meta.RevertsActionID,
		meta.PreconditionHash,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("proposing action: %w", err)
	}
	return id, nil
}

// Approve marks an action as approved and returns it. A proposal queued
// for a recommendation revision approves exactly that revision in the same
// transaction; if the recommendation was revised since, nothing changes
// and the error wraps recommendation.ErrRevised (C04).
func (s *ActionStore) Approve(
	ctx context.Context, queueID, userID int,
) (*QueuedAction, error) {
	return s.approve(ctx, queueID, userID, nil)
}

// approve approves a pending queue row; a non-nil expectSQL also requires
// its proposed SQL to be exactly that text (an approval card's SQL).
func (s *ActionStore) approve(
	ctx context.Context, queueID, userID int, expectSQL *string,
) (*QueuedAction, error) {
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var a QueuedAction
	err := pgx.BeginFunc(qctx, s.pool, func(tx pgx.Tx) error {
		var err error
		a, err = scanQueuedAction(tx.QueryRow(qctx, approveQueuedSQL, userID, queueID,
			expectSQL))
		if errors.Is(err, pgx.ErrNoRows) {
			return refusedApproval(qctx, tx, queueID, err)
		}
		if err == nil {
			err = checkExpectedProposal(qctx, a)
		}
		if err == nil {
			err = claimChange(qctx, tx, a)
		}
		if err == nil {
			// An accepted yes to this SQL ends a prior "not now" on the
			// same local queue. Permanent table holds require withdrawal.
			_, err = tx.Exec(qctx, `UPDATE sage.change_answer ca SET approved_at=now()
				FROM sage.action_queue old
				WHERE old.id=ca.queue_id AND old.proposed_sql=$1
				AND old.status='rejected' AND ca.approved_at IS NULL
				AND (ca.answer='not_now' OR ca.withdrawn_at IS NOT NULL)
				AND ca.answered_at <= $2`, a.ProposedSQL, a.ProposedAt)
		}
		if err != nil || a.RecommendationID == nil {
			return err
		}
		return approveRevision(qctx, tx, a, userID)
	})
	if err != nil {
		return nil, fmt.Errorf("approving action %d: %w", queueID, err)
	}
	return &a, nil
}

// A content hash alone cannot bind the finding, revision and supplied SQL.
func approveRevision(ctx context.Context, tx pgx.Tx, a QueuedAction, userID int) error {
	rec, err := recommendation.ApproveTx(ctx, tx, *a.RecommendationID, a.ContentHash,
		"user:"+strconv.Itoa(userID))
	if err != nil {
		return err
	}
	if rec.FindingID == nil || *rec.FindingID != int64(a.FindingID) ||
		a.RecommendationRevision == nil || rec.Revision != *a.RecommendationRevision {
		return recommendation.ErrRevised
	}
	var forward, inverse string
	err = tx.QueryRow(ctx, `/* pg_sage */ SELECT forward_sql, COALESCE(inverse_sql, '')
        FROM sage.recommendation_revision WHERE recommendation_id=$1 AND revision=$2`,
		rec.ID, rec.Revision).Scan(&forward, &inverse)
	if err != nil {
		return err
	}
	// A dropped index's undo is queued in the form it runs in (CHG-05).
	if !recommendation.SameApprovedSQL(forward, inverse, a.ProposedSQL, a.RollbackSQL) {
		return recommendation.ErrRevised
	}
	return nil
}

// Recovery is authorized by the locked original action. A forward proposal
// cannot opt into this branch by merely setting a non-null action ID.
const approvalEvidenceSQL = `(
    CASE WHEN q.action_type IN ('restore_dropped_index', 'revert_action') THEN
        EXISTS (SELECT 1 FROM sage.action_log a WHERE ` + recoveryEvidenceSQL + `
                FOR UPDATE OF a)
    ELSE q.reverts_action_id IS NULL AND EXISTS (
        SELECT 1 FROM sage.findings f
         WHERE f.id = q.finding_id AND f.status = 'open'
           AND f.acted_on_at IS NULL AND f.resolved_at IS NULL
         FOR SHARE OF f)
    END)`

// approveQueuedSQL atomically checks expiry, status and evidence.
const approveQueuedSQL = `/* pg_sage */ UPDATE sage.action_queue q
	 SET status = 'approved',
	     decided_by = $1,
	     decided_at = now()
	 WHERE q.id = $2
	   AND q.status = 'pending'
	   AND q.expires_at > now()
	   AND (q.cooldown_until IS NULL OR q.cooldown_until <= now())
	   AND ($3::text IS NULL OR q.proposed_sql = $3)
       AND ` + approvalEvidenceSQL + `
	 RETURNING ` + queuedActionColumns

// NilIfEmpty returns nil for empty strings.
func NilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ProposeTx records the proposal in the same transaction as its evidence and requester.
func ProposeTx(ctx context.Context, tx pgx.Tx, databaseID *int, findingID int,
	sql, rollbackSQL, risk string, meta ActionProposalMetadata) (int, error) {
	return insertProposal(ctx, tx, databaseID, findingID, sql, rollbackSQL, risk, meta)
}
